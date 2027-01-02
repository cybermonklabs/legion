# Envoy architecture

The Go module `github.com/sjawhar/envoy` holds six of Legion's servers: the listener (Envoy, the event bus agents coordinate over), the role service, the read service, fan-out, the Dispatch server and the secrets broker.
Agent host plugins reach the listener and Dispatch through `@legion/envoy-client`.
The daemon calls the listener and Dispatch, and reads Envoy's stream.
`AGENTS.md` says how to work here, and `docs/site/src/content/docs/dispatch/envoy.md` at the repository root lists the topics and payloads a subscriber receives.

## Parts

The six share one module, which pins their dependency versions, and one image; the module is no component boundary.

- The listener (`cmd/listener`) takes webhooks in, routes events over NATS JetStream and delivers them to sessions.
  Its durable state lives in NATS JetStream, in key-value buckets and the notification stream; the process keeps copies and short-lived records that a restart may lose.
  A successful repair that leaves only missing operator-provisioned buckets (`bus.CopiedBuckets`) resets the restart count and keeps reporting them until the operator creates them.
  Its own durable always uses `listener-<machine id>`, while `ENVOY_CONSUMER_NAMES` selects session consumer names alone.
  The sessions' selection marker gates their consumer calls, never the listener's own durable bind or correction.
  The listener saves a verified checks settlement under its claim ID before sending it, so a replacement listener can resend the same envelope without another GitHub read.
  A retry still depends on the claim's generation and verified snapshot, which a change in the head's CI evidence can invalidate.

- The smallest listener that the infrastructure components build has 512 MiB.
  The HTTP webhook body budget defaults to 64 MiB and can be set with `ENVOY_WEBHOOK_BODY_BUDGET`.
  When cloud queue intake is enabled, both reader lanes share a separate 64 MiB budget for decoded bodies.

- The listener keeps its own reports until NATS has them (`reportKeeper`, `cmd/listener/kept_reports.go`): its exceptions, the wakes its routes report, and `listener_ready`.
  The stop tries what is kept again at once, within its 10 s for the HTTP server (`stopHTTPGrace`) and before the NATS client drains.
  Where the steps before it, such as the hand-back of the durable's messages, have used those 10 s, it waits for no further try, and names and counts each report that is left.
  The keeper holds at most 10,000 reports and 32 MiB of them (`keptReportsMax`, `keptReportBytesMax`), counted as each report's whole message, the texts kept beside it and 1.5 KiB.
  A report that NATS refused, that found no room, or that was left at the end logs one line with its `kind`, `report_topic`, `dedupe_key`, `cause` and `attempts`, and counts in `envoy_listener_reports_dropped_total`.
  The line is ERROR `listener exception publish failed` for an exception and ERROR `legion wake report not published` for a wake, or WARN for a wake that was left at the end.
  The stop waits for that line within its 10 s, also where NATS refused the report just then.
  A report made after that is tried once, and the listener waits for its end after the drain.
  There it first waits for each role handover, each delivery and each publish or send that still runs, for the role forwards that one started and for the `listener_ready` loop, since each can raise a report, the 10 s end no request, and a drain without a connection waits for no delivery.
  The drain and all of these waits share 13 s (`stopClientDrain`), however long the steps before them took.
  At their end the keeper takes its last step (`terminate`), also where the 13 s ran out: each report that is still open logs its line and counts as `stopped`, and one that is made after that is named at once and not tried.
  A try that NATS takes in the moment of the last step is named as lost although its report is stored, and of a listener that is killed only the WARN of each first failed try is left.
  A fan-out refusal whose exception is dropped so also clears the attempt record that the refusal wrote, and no later one of the same key, so an identical redelivery decides the refusal again and makes a new exception, where it would otherwise be skipped as already attempted.
  The record is this process's own.
  Where two pods share a machine id and a message's exception and its acknowledgement both failed, the pod that takes over judges the message again, so its sender can get the kept exception beside a delivery or beside a second exception.

- CI settlements separate a run-level census from name-level compatibility fields, because distinct workflows can use the same check name.
  One conservative current-run projection supplies reporting, readiness, waiting, and semantic publication identity.
  Known members of an incomplete newest Actions attempt are current and other recorded runs of its suite are unresolved; publication waits for completion and complete membership, including copied jobs, whose attempt only a read of the rerun's jobs gives.
  A run of no recorded attempt counts as replaced only where its recorded time, a queued run's included, is before the newest attempt's start, since a later one can be of a rerun whose facts have not arrived.
  That an earlier unfinished run is over rests on GitHub starting no attempt before the last ended.
  A later attempt is complete only once its workflow run's end is on record and the suite's completion is not older, since that completion names no attempt and an earlier one's can arrive late.
  A completion up to 2 seconds older counts as its own where the end before is on record and differs (`completionMargin`), so that a small difference between GitHub's messages costs no read; it is not measured.
  A check run that a workflow posts belongs to no attempt, so no rerun replaces it.
  A renamed check run counts under its last name wherever the times of its stored copies show which one that is.
  Where they do not, because it stands under two names with one time and one state, a completed copy lacks its end or a copy has no time, a report says only what holds for each name that can be the last.
  A name that the times show to be earlier than another is not one of them.
  A run that an App or a workflow posted then replaces no run, and is replaced once a newer run whose name is known stands under each of those names, of the same App and, for a run that a workflow posted, in the same suite.
  A job that no rerun of its own workflow run replaced counts in the group of each of those names: a group needs a job whose name is known to replace another, every start and every skip in it counts, and the job is replaced once its group is, under each name.
  Such a run is unresolved where its copies hold different results and their times do not show which came last.
  The run-level view takes the App, the suite, the link, the attempt and the start of a run from all its stored copies together, since one copy can lack what another has, and they decide whether the run is a job or was posted; a job that counts under several names takes the start of its copy under each, where that copy has one.
  A run whose App no copy has is a job where the record holds its attempt or its link is a job's.
  A GitHub Actions run with no recorded link or attempt can be either, so it is unresolved, replaces no run and is not replaced, and no job of its suite and name replaces a job of another workflow run; a posted run whose suite no copy has replaces no run and is not replaced either.
  Jobs whose suite no copy has share no attempt, since nothing says that they belong to one workflow run.
  Across workflow runs, a whole group replaces one of its name, file, and event if its newest attempt and jobs all started later, none is skipped or neutral, and neither suite lacks an attempt.
  A group beside a count of zero can be replaced too, once that count is its attempt's own end.
  Workflow run ids never order execution, and missing workflow facts alone ask for no GitHub read.
  A settlement names the ids of the runs that these rules replaced (`superseded_run_ids`), since the projection alone holds the membership and starts that prove a replacement and no consumer can repeat it.

- The listener sends a saved settlement only while the record still reports the same, the runs of the merge window and of the merge bot apart; otherwise the listener releases the claim and makes the event again under a new generation, since a consumer drops a changed event that keeps its dedupe key.
  A new run of the merge window lets the saved settlement go out and is reported in a second one, with no further GitHub read.

- Publication of a settlement also needs the membership of a first attempt: GitHub's own run count of its completed suite, where an absent count is not known and holds the head, and a supplied zero is complete, at any attempt, where the record holds no job of that attempt; beside a job, it needs the attempt's end, and a zero later than that end leaves the suite's jobs unresolved.
  A workflow run with no job holds it until the run or its suite ends, while nothing failed.
  A head held for its suites' membership, with the webhook mark or without it, asks for a read through the held-head backoff; Dispatch's CI verify loop answers it, also after `ci-lane serve` stops the CI reconcile.
  Dispatch's record watch marks each write that this rule does not settle (`SettlementReady`).
  Label-only facts, unchanged redelivery, and later news of a superseded run that the record already holds, in retained history alone, do not rearm settlement.
  A change of which recorded runs are replaced settles the head once more, a replaced run that is current again included, since no consumer may keep a result that the record has reversed.
  A superseded run that a name-level field still shows refreshes that field in one more settlement, whose current runs are unchanged.
  Existing record and payload bounds refuse overflow instead of truncating structured details; the payload bound is held on the encoded event at the publication alone, since no run of a name counts as replaced while one workflow run of that name has no recorded start, and a write refused for the event of that moment would lose a result.
  A refused event leaves the hash of its snapshot in the record (`refused_hash`), which stops a second try and settles nothing until what the event reports changes, as when the run list becomes whole or the merge window's result moves, neither of which the hash holds; the record takes each later write, and while it lacks a workflow run's start or attempt, or its run list is not whole, the listener asks for a read through the held-head backoff.
  `check_runs`, the status groups, `check_runs_by_app`, and `concluded_runs` retain their name-level policy, while `check_run_details` and derived `run_counts` report distinct runs.
  A `status` in `check_runs` or `check_runs_by_app` comes from the run-level view instead: only a run that the head still waits for has one.
  So two reads of one generation can differ in it, and nothing shows which is newer.
  The merge window drops a `status` that one of them gives for a run and the other does not (`statusesBothGive` in `internal/dispatch/delivery/window_checks.go`), since a `status` does nothing there but make the window wait.
  In the published event, a name whose newest run has no end on record under it, because the run was replaced or renamed, stands in the group of a finished run of that name, a failure first, or in `skipped`, because an earlier daemon reads a run in no failed, cancelled or skipped group as a success; `check_runs` keeps the run, since the merge window never takes a run without a conclusion as a pass, and with a lower id there a late older event would read as newer.
  Empty or unreadable run evidence proves neither zero failures nor all passed, and unreadable supplied counts do not discard readable details.

- An unfinished run of the newest rerun stops holding its head once that rerun's end, its suite's own completion and every member are on record, since the run's own end can be lost.
  It stays current with the status it last had and counts as running or queued, so the replacement rules apply to its group, and where a webhook has written the record the listener asks for a read of its result also after the settlement; an unfinished run of a first attempt still holds.
  In the published event's status groups and `check_runs` no pass of its name stands for it, whichever run has the higher id: the name leaves `passed` and its `check_runs` entry omits the conclusion, because an earlier daemon would read either as its result.

- A record past its bound stores its whole run list compressed (`packed_runs`) and chooses no run to drop, since a further re-run, a skipped job, a higher count or a missing source can make a replaced run current again, with its own result and link.
  A list that takes more than 4 MiB unpacked is never packed or read, so that one record cannot take a reader's memory: its record is refused at the bound.
  It then says `runs_whole` false and holds a suite that never completes, so an earlier listener settles nothing and an earlier Dispatch takes no CI result from a list they cannot read; it is not marked overflowed, since a listener refuses each delivery to such a record and answers it as taken.
  Two readers are the exception, since such a record still holds the newest run of each check name: the merge window, where CI events do not serve Dispatch, and the copy that Dispatch keeps of a merged commit's runs.
  A record that an earlier listener wrote back without the list, or dropped runs from, keeps that suite until a listing brings the runs, since otherwise the next write here would let that listener settle what is left.
  Every write is held to the record's bound, a settlement's claim and Dispatch's hold too: one that would pass it marks the record overflowed, since a refusal that left no mark would be tried again at each pass, and only a write that adds nothing to a record past its bound still lands.

- An older listener drops each stored field of the CI record that it does not know from every record it writes, and Dispatch then puts the field back.
  Where that write voids a settlement's claim, it can void it again and again, and with `ENVOY_CI_VERIFY` on a head can stay without a settlement.
  So the change that adds such a field enters it in `listenerFirst` in `internal/cistore/stored_fields_test.go`, and the listener is released before Dispatch.
  The test there fails for such a field that is not entered, and for a later field that none of its records sets, unless only the listener writes it.

- An incomplete CI run census, which an earlier build's write leaves, proves no run of any App current: its settlement reports each surviving run as unresolved and names none as replaced, also under a claim taken while the census was whole, and says that the result is incomplete before any count.
  Those runs include the ones only a per-App row or the concluded run below a check still holds, and a queued or running one holds settlement unless the recorded facts show it replaced or its rerun ended, as in a whole census, though its settlement still names no run as replaced.
  A record marked whole that holds a run, or a newer result of one, outside its run list, as an earlier build's listing can leave it, is read as incomplete too; the stored mark stays, since Dispatch decides required checks by it, and no write of this build makes a record so.

- A settlement reports one record, from that record's content alone.
  A head can have a second record, under another name of its repository, and nothing that happens to it writes to the first, wakes it, settles it or changes whether its run list is whole: a copy of another record's runs would have to stay right against every listing, claim, mark, expiry and earlier build, and no transaction spans two records.
  So one can lack a failure that the other holds, after a rename, a move or a change of letter case between two results.
  Commit statuses can also be stored under a lower-case repository name beside check runs under GitHub's spelling.
  A full listing reaches every record of the head under a name that differs in letter case, in one write each, and carries only what GitHub listed.
  A run that a record holds and a full listing leaves out is kept, one that only a per-App row or a concluded run held included, since a listing that leaves it out proves no replacement.
  An incomplete record carries no head by itself; an existing full-head reconciler listing brings the head's completed suites and the runs the verdict rule leaves out, which their suites still count.
  An incomplete census alone asks for no read, before a settlement or after it, since that settlement already says that it is incomplete; a head that something else holds still asks for what holds it.
  So its settlements stay incomplete until a read made for another reason brings the listing, such as the whole read that Dispatch asks for to decide a check of an issue.
  A head whose event was refused asks until its census is whole: a refused event tells nobody, and it lists every run as unresolved, so a whole census can bring it under its bound.
  Recovery advances the publication generation and restarts the quiet period even when run evidence is unchanged, while canonical hashes and matching verified-settlement evidence remain compatible.
  A settlement verified under the earlier name-level snapshot keeps its standing until its record changes, so an upgrade withdraws no verified result.
  A verified settlement keeps the name-level hash as well, the one form an earlier reader of the record checks, so the run-level hash beside it adds no deployment order of its own.

- The read service (`cmd/catchup`, `internal/catchup`) takes the heartbeats of the sessions of the native path, which store nothing themselves, and writes each process's presence.
  It also takes the calls by which a session says what it follows (`list`), gets the mail that it lacks (`mail`), says up to where it has handled all (`receipt`), turns down a copy that its host can never take (`refuse`) and looks at stored messages that it need not follow (`read`).
  It tells a heartbeat that carries a `mail` part how the session's list and its newest copy stand.
  A program of which one copy at a time does the work can ask in its heartbeat whether a newer copy runs.
  The service writes the copy's own presence first and then reads the others under the same name, so the newer of two never hears of the older, and the older hears of the newer at its next heartbeat.
  It keeps nothing for that answer: a copy counts by its id, which begins with the time of its start, and for 300 seconds after its last heartbeat.
  The answer is no lock, and a clock that runs ahead makes its copy the newer one.
  For the operator it says how a session's mail stands (`report`), gives handled mail once more (`give_again`) and repairs a place that lies above every copy (`set_place`).
  For the tool that moves a session back to the old path it ends the session's list (`move_end`), and counts what of its mail stays on the new one.
  Several replicas share the heartbeats through one queue group.
  For 91 seconds after its start and after each loss of its connection, a replica takes every heartbeat instead, since the hub gives a connection that has died its share of the queue for up to 80 seconds.
  A connection from that queue that is lost while its login is being replaced counts as such a loss too.
  It uses two logins, so that the one that answers a session has no right on any store.
  Its stores can stand on two sets of NATS servers, the log's and the mail's: it then answers on the mail's servers alone, and its storage login signs in once on each set.
  It works out the address of each answer to a session from the request's subject and `request_id`, and never uses one that it is given: between two accounts nobody can see where that leads.
  Only the operator and the move tool name an address themselves.
  The service answers the operator there alone where the address lies below `natsgrant.CatchupOperatorInbox`, and the move tool where it lies below `natsgrant.CatchupSessionMoveInbox`; for any other one it reads and stores nothing.
  It keeps a record of itself beside the presences, since every reader of a missing presence relies on it.
  A replica writes that record only while it takes heartbeats, and only once it has taken them for 41 seconds without a break: otherwise a service that comes back only for a moment, again and again, would make sessions at work look gone.
  The hub ends each login after at most 10 minutes, so a replica signs in anew before that and leaves the old logins only once the new ones take heartbeats.
  `cmd/catchup/README.md` holds its settings, metrics, logs and lifecycle.

- `internal/catchup/mailrules` holds the rules of session mail as pure functions: which topics a session has, which mail it lacks, how a loss is told, and what a receipt changes.
  Its import guard (`checks/subject-order/depguard.yml`) allows no store, connection or clock, so that a model in its tests can play every order of events with a loss in each store.
  What a caller could not read is a fact of its own, never an empty value: a rule that takes an unread store for an empty one loses mail and says nothing.

- `internal/catchup/stores` reads and writes what session mail keeps in NATS, and decides nothing about the mail.
  A value that the leader's index names and that can't be read is an error, never an empty key: taken for empty, it would be written over.
  A call asks that index once for all keys of a session: the answer proves each key that it leaves out empty for the rest of the call, also before a first write, until that key was found or named, or a write of it was sent.
  Whoever looks whether the copy of a list still is as it was read goes by no earlier answer, since another replica can have written the first copy after it.
  A write without an answer counts as neither stored nor refused: each key keeps one value, so a later write can hide it, and another value there proves no failure.
  `topology.ServersOf` says on which set of NATS servers each request goes, and a request for a stream that it does not name is an error before anything is sent.
  A record is written only while the connections to both sets still stand, since what was read on the other one decides what is written.
  All connections of one replica share 1,000 places for reads, divided among the kinds of request, so no kind keeps out another.
  The bound exists because a NATS server drops every JetStream request that waits there once 10,000 do, those of other programs too.
  A question for an index waits for one of 8 places for its stream and its kind before it takes a place for reads, and never for the shared question after the stream's state.
  The reads of the list of private projects take none of these places, and have a bound of their own in `internal/privatelist`.
  A write keeps the JSON fields that this build doesn't know, nested ones too, so two builds side by side erase nothing of each other's.
  `internal/catchup/listentry` holds the form of a list's entry in the log and imports no NATS client.
  The topology step gives an `envoy_stream_id` to each of the four streams of role mail.
  A store that names no `envoy_stream_id` is refused.
  The topology step gives one to `ENVOY_MAILBOXES`, `envoy_session_records`, `envoy_fanout`, `envoy_private_projects` and `envoy_transfers`.

- `internal/privatelist` keeps the list of private projects of one NATS connection in memory, for any service that judges by it, and imports nothing of the read service.
  It asks the leader of `envoy_private_projects` once a second for the state of the stream, and reads the whole list again once the last number, the time of the last message or the store has changed.
  No question waits for the one before, so one lost answer hides no change.
  A question ends after 10 seconds, its repeats included, and there is one reading at a time, which sends one request after another, so a connection has at most 11 questions and one read open.
  A list that the leader has shown to be out of date is unread at once, until the values are read.
  An answer that names another store or the same number counts only if its question went out after the last one that counted, so a late answer brings no old list back.
  Without an answer, the last reading counts for at most 60 seconds from the sending of the last question that was answered, by the monotonic clock and by the wall clock: the first stands still while a machine sleeps, and the second can be set back.
  A lower number of the same store is no answer while a reading counts, since a server that is behind gives it.
  After the 60 seconds it leads to a new reading, since a stream that was restored from a backup keeps its identity and has a lower number.
  A restored stream that has come back to the same number shows by the time of its last message.
  A lost and restored connection has no list until it has read the whole one.
  The list counts as whole only if its key `synced` and each deletion carry the condition header that Dispatch's writes have, and `synced` holds a time that the NATS server did not write (`bus.PrivateProjectsMarkerCounts`), by which the listeners and Dispatch's own passes go too.
  Every other key is a private project, whatever its value says, so no value can make the list unread.
  A list without that proof is unfinished and not unread, since an unread list still lets out the mail of a session's own projects.

- The packages of the read service that keep the sessions' lists and give out their mail are cut by what each may know.
  The brackets name which of the others a package may import.
  `internal/catchup/mailrules` (none of the others) decides, and imports no store, connection or clock.
  The waits that rest on what the stores have answered stay in `lists`.
  It writes a list that fan-out has passed over again at most once an hour, by the time at which the log stored it.
  It finishes a writing that another call began only once that call has had 5 seconds for it.
  It takes a number at which the log's leader finds nothing for empty only 10 minutes after it first looked there.
  One rule stays in `calls`: whether a number of a mailbox has ended unread, by the 71 hours of the store and the ten minutes for which it is asked, and since when mail is missing then.
  `internal/catchup/forms` (`stores`, `mailrules`, `listentry`, `jsonobject`) turns stored values into those of the rules and back.
  `internal/catchup/topics` (`stores`, `mailrules`) judges what a session may follow, by its rights and the private projects, whose list `internal/privatelist` keeps for each connection to the log's servers; a topic that cannot be judged now waits, and is never refused for that.
  `internal/catchup/lists` (`forms`, `stores`, `mailrules`, `listentry`) keeps one session's list right across the log, its copy and fan-out's row.
  It also follows the handovers from one session to the next, and notes in the reader's record the sessions whose mail comes to it.
  The thousands of the log's numbers that waiting sign-ins need in the server's memory are read in the order of the log and not of arrival, so that the server loads each block once.
  `internal/catchup/copies` (none of the others) reads one stored entry of a mailbox, and says what of it a session may get.
  `internal/catchup/chains` (`copies`, `stores`, `mailrules`) reads what a session lacks of one mailbox, and gives out only copies that fit without a doubt.
  `internal/catchup/backlog` (none of the others) decides which old copies to read next, and what a session hears of them.
  `internal/catchup/oldmail` (`backlog`, `chains`, `copies`, `lists`, `stores`) brings those copies from the servers.
  `internal/catchup/duties` (`lists`, `stores`) does what one replica at a time does for all sessions.
  `internal/catchup/search` (`stores`) looks through the log for the stored messages of a topic, page by page, and never says that it has looked further than it has.
  `internal/catchup/calls` (`lists`, `topics`, `chains`, `copies`, `forms`, `search`, `stores`, `mailrules`, `listentry`) answers what a session, an operator or the move tool asks, and knows no subject of a call, no login and no metric.
  The duties get two of its steps as functions, since both judge replaced sessions: the one through an open look, and the one through the names of a renewed list.
  `internal/catchup/stores` (`listentry`, `jsonobject`) reads and writes the stores of the session mail.
  `internal/catchup/listentry` (`jsonobject`) holds the form of a list's entry in the log, which fan-out reads too.
  `internal/catchup/jsonobject` (none of the others) reads and writes a JSON object, and keeps the fields that this build does not know.
  `internal/catchup` (all of them) holds what `calls` does not know: the logins, the subscriptions, the places and the metrics.

- In `internal/catchup/calls`, a page of mail, a page of stored messages, a report and a refusal take the list of private projects after they have read the last copy or text, so a project that became private while they read is hidden.
  An end by a move takes it again after each part of a mailbox that it has read, and counts that part by it.

- An operator's report goes through the page that the session would get now, so whatever ends that page is a reason in the report.
  It writes nothing, and a fact that could not be read is absent and named in `unread`, never 0.
  Only a page of mail is handed on to the replica that reads old mail: a report from another one names `old_copy` in `unread`, and a repair waits there, until the same call reaches that replica.

- The readers of `internal/catchup/search` have twelve fixed names (`topology.CatchupTopicDurables`), so the server itself keeps all replicas together to twelve searches, and no login needs a right on readers of any other name.
  A server can give a new reader the state of an earlier one of its name, so a reader whose own count is not 0 when it is made is deleted before its first pull, and the page takes the next name.

- `internal/cicopy` reads CI references for the read service and the listener's session relay, also where they are from before the repository got its present name.
  The read service checks the event through `Reference.Event`; the relay checks the event itself.

- A page of stored messages is judged message by message, never by the topic that was asked for, so a wildcard brings nothing from the lanes of another session, a role or Envoy.
  Where a message has another first name, both names count, and a session that this one replaced is another one here.
  One that a listener handed over without its first name goes only to a session that may see every project, and its source is not checked, as in fan-out.
  The subject under which the log holds a message is judged first (`visible.JudgeSubject`), before its text is read, since texts are the costly part, and then the text, as in a page of mail.
  Only messages that the page gives or names count toward `limit`; a hidden or forged message takes no place.
  The first page keeps only the number and subject of passed messages for its comparison with the leader's count, never their hidden texts.
  What the subject alone withholds stays withheld whatever the text says.
  A message whose right cannot be read now ends the page before it, and a page that could not move for that is no answer.

- A session's list counts from its place among the messages, so it stands in the log, and `envoy_session_records` holds a copy that every call reads instead.
  A list is written in three steps: into the copy as one that is being written, into the log on the condition of the entry that stands there, and into the copy as the newest.
  A change of which nothing is taken, because each topic that it adds waits for the private projects, writes no list, and its answer names the one that stands.
  Every other change writes one, also where nothing differs, so that an older call on the same base is not taken after it.
  Whoever meets an unfinished entry reads the log and goes by the entry's id, since a refused write and one without an answer prove nothing.
  Until then no call decides by that list, unless the entry is a mere renewal.
  A loss is noted in the session's record before the list goes on, so a stop between two writes can tell a loss twice and never hides one.
  A call that settles a list reads the copy before the record, so a slow one can hold an older copy beside a newer record.
  Before it writes such a record it therefore reads the copy once more, unless it has written the copy itself, and begins anew where the copy has changed.
  It does the same after a write of the record that another replica can have made with the same bytes.
  A call that goes by the last finished list, such as a receipt, reads the record before the copy instead.
  Whoever takes up an entry that somebody else has left unfinished writes that into the copy first, so of two calls at once only one notes its loss.
  A call that goes on with its own entry after another write of the record does the same, so it leaves the record alone where somebody else has finished that entry meanwhile.
  Its answer then names the gap that they have noted for the entry, as if the call had noted it itself.
  The write that notes it also names what was lost: the new identity of a store, or in `noted_list_lost` and `noted_list_again` the number of the list.
  So a call that has read the older copy at the same moment finds the loss noted, brings the copy up to date and tells nothing; a lost `base` that a program names comes with a gap at each call all the same.

- Where both the log and the mailboxes get a new identity, fan-out stores the log's new value before that of the mailboxes, so a call reads the identity of the mailboxes first: whoever sees the new mailboxes sees the new log too, and notes both as one gap.
  A gap for new session records or for a new `envoy_fanout` begins at the store's `envoy_recovery.at`, if its `envoy_recovery.before` is the identity that the session's record names, and else 72 hours back.
  A session without a record goes by the records that its copy names, and without a copy by those in which its list was last compared.
  The key of the duty `lists` names these stores in `done_for`, and for a session that the comparison has left open in `open_from`: that keeps what `done_for` said before, since `done_for` then names the new stores already.
  The very first comparison has none before it, so a session that it leaves open has to give its whole list.
  Where the records and the log are both new, one backup can have brought back both, so each program has to give its whole list, and that list brings a gap of its own.
  This does not hold for a log that lost nothing (`stores.Identity.LostNothingSince`): it has kept its `envoy_stream_id`, and the name in the copy is the one just before the present one, with a last number above 0 that both hold.
  Under the log's own id fan-out writes such a number only once it has seen that the newest message of its places still stands.
  A session that was away for two changes names neither of the two, and the first can have been a real loss, so it hears the longer gap.
  A number of a store counts only under the identity of the store under which it was read.
  A recovery gives the mailboxes their new identity before the log gets its own.
  A log that lost nothing keeps its `envoy_stream_id`, and fan-out gives it a new loss value beside the new mailboxes, so its identity is another one all the same.
  A number of the log counts under the identity just before the present one too, up to the last number that both hold (`forms.CountedIn`): for what a session or its reader has handled, for a CI event that a session asks for by its number, and for the message of a copy that is refused without its text.
  Fan-out's row names two identities of the log, its own and that of its list, and the number of the list counts under the second alone.
  After a loss in the log fan-out stores the row of a session only once it owes that session something.
  Until then an earlier row that names the list in force is no sign that fan-out has passed it over, and a heartbeat does not call the list read.
  A list leaves with its age only where fan-out's row names that very list.
  A row that still names the one before it says nothing of what came after, so a list or a handover that the log has lost goes back into it and brings a gap, also once the one before it has left the log.

- The service keeps no page of a session's mail and no answer: each call reads the stores anew.
  What a page has found stands in the session's record before the page goes out, so a stop between the two can tell a loss twice and never hides one.
  What one call finds at once for one mailbox is one gap, also where it has noted a part of that while it put the list right; a gap of an earlier call stays by itself.
  A page and a receipt that touch the mail of replaced sessions write the records of those first, and the session's own last.
  Before all that a receipt ends the losses that it names, each in the record that holds it and by a write that needs no list: so a full record gets room, whatever else is wrong with the session.
  A loss that shows while a session's list or its place is put right goes into the record also where 32 stand there, since nothing goes on before it is told: it joins an open one of the same mailbox, or it stands as one more.
  Every other gap waits for room.
  The write that sets a session's place for a move notes the move's number in the record as `move_lost`, only where the move's record names a loss on the old path (`lost`) and the move brings no gap of its own, which would cover all that was lost before it.
  Before its copies, a page of mail judges these losses by the rights of its reader, and the write that notes the gap takes `move_lost` out.
  The gap has the earliest time of what the reader may know of; where that is nothing, or the move's record names another move by then, `move_lost` goes out without one.
  Where the move's record is gone, nobody can tell any more what was lost, so the gap goes to every reader and begins 72 hours before the page, or earlier.
  Where that record cannot be read or does not say how the move ended, or one of its losses cannot be judged now, `move_lost` stays for a later page, and until then the mailbox of a replaced session counts as unfinished.
  While `move_lost` stands, a heartbeat's answer says `given_again` about once in ten minutes, as it does for a copy that can still come late.
  A copy that its reader's rights hide is passed, and the record keeps its number: whoever reads the mailbox of a replaced session next hears once that mail may be missing, without a look at that copy, and until then that mailbox counts as unfinished.
  A copy that a page has told as missing is still asked for until its 72 hours are over, whatever receipt comes, since a server that was down can bring it: until then the mailbox of a replaced session counts as unfinished, and the session's own mail does not wait for it.
  Whoever goes by the list of a replaced session reads that session's record before the copy of its list, since its sign-in writes the record first and the list last: so a write that rests on an older list fails at the record.
  The name of a replaced session leaves the record only once two looks, 60 seconds apart, have found its mailbox finished or read by another session, since a server that led the stores before can still answer with older values, or where 1,000 newer names leave it no room.
  Each write that puts the name in ends the first look, and it writes also where the name stands there already: so a look that began before that write is refused.
  What a heartbeat, a page and a receipt say of such a mailbox does not wait for the second look.

- When a session wakes over a handover, its sign-in reads the record of the former reader once, and notes as `former_handled` the highest number of the log that this reader has handled or has confirmed in its own mailbox.
  Where that record cannot be read, the sign-in is `unavailable`.
  An event of a topic has the same number of the log in each mailbox, so the session's own copy of one at or below `former_handled` says `maybe` where it would say `no`: the former reader can have handled the event in another mailbox.
  A copy that names the session, by its address or in a mention, or that went to a role never says `maybe` for that, and a number of a log before the last one counts for nothing.
  A message whose mention keys take more than 16,384 bytes is stored without them, and its text still shows whom it mentions.
  Nothing shows it where Envoy's word stands in place of a text that was too large, so such a copy can say `maybe` to a session that it mentions.
  Where the log was restored between two wakes, the higher of the two numbers stands, and where that is the one of the new log, an open copy that only the old log held says `no` again.
  A copy in `given_again` always says `no`, also one of the session's own mailbox that comes late.
  `maybe` is no proof: the former reader can still have an event below that number open, or may never have got it.
  `no` is none either, since a message that the former reader had handled counts only once the service has its receipt.
  Apart from the copies above that say `no`, at most 16 such messages reach both agents without a word.
  Of those that the former reader had in its own mailbox as well it can be more, above all while the service answers none of its receipts.
  What the former reader handles in another mailbox after that sign-in does not count: from then on two sessions run that follow one topic.
  `former_handled` goes out once the session's own place has reached it.

- After a loss of the session records or of the mailboxes, nobody knows any more how far a replaced session or its reader had come.
  So the first write of the session's record under the new stores notes the newest number of the mailboxes as `maybe_up_to`, also where the record is gone and the service takes the session's list back out of the log.
  Whoever reads the mailbox of a replaced session gets each copy up to there with `maybe`.
  Mail that arrives after the loss and before that write says `maybe` too.
  A lost copy that fan-out makes again after that write has a higher number, but the record still has the number of the log that the session and its reader had each come to.
  So such a copy says `maybe` too where its number in the log is not above one of these two, and `no` where it is above both.
  This counts only while `maybe_up_to` names the present mailboxes: without a loss such a copy is one that fan-out wrote late, and it says `no`.
  For a session's own copies only the place of another reader counts.
  Where the log has a new identity as well, such a number counts up to the last one that both logs share, and a number of an earlier log counts for nothing.
  Where the new mailbox refuses the copies of the replaced session, fan-out marks that session as behind, its place goes on without them, and that write does not wait for them.
  They come later with higher numbers, and after a loss of the mailboxes the same rule holds for them.
  After a loss of the session records, or where the loss took a place back to 0, they say `no`, although somebody can have handled them before.
  A session's own copy still says `no` while no other session has read its mailbox.
  A session that moves over from the relay has no entry in the log, so its record gets no such note.

- A copy for a session that a host has named as replaced is mail for the caller, proved or not, since fan-out puts such a copy there only for a handover.
  What an event says of that session goes out only once a call has followed its handovers to the caller, and the same holds for its mention keys.
  Handovers count together only if they stood together: on a way of two or more each one is read a second time at the end, and a list on the way that is being written and leads elsewhere is brought to its end first.
  A receipt and a refusal bring none to its end: the receipt leaves such a name as it is, and the refusal says "try again".
  So while the log is full and takes no entry, a session gets no mail and no heartbeat mail as long as a session that it replaced has such an open handover or wake.
  The caller's names keep that as `led`, and a name that leads here leaves the record only after it, since nothing can prove it once the replaced session's list has ended.
  Only a name for which 1,000 newer ones leave no room goes without it.
  A page doesn't wait for that write.
  Where the log's leader answers that it does not hold a handover of this log, the minute for which own mail waits counts from the `since` in the copy of that handover, so the page goes out.
  Once such a page is built, the service settles the replaced session.
  That writes the handover back where fan-out's place has reached its number and fan-out's row for the session does not name it, so fan-out has gone past it without reading it.
  Where fan-out has read it, or has not come that far, this writes nothing.
  It has a second at most and decides nothing about the page.
  An operator's report names the same time and writes nothing.
  The word that a project is gone tells of the rights of the session whose mailbox holds it, so every other reader gets a gap in its place, and it never counts as a copy that the rights hide.
  The rights are judged after all reads, and a page goes out only on the connection on which it was judged, and only while the service knows when that connection ends.
  The word `member` of a session's rights says whether its person sees every public project, and without that word the session counts as one of a person who sees only some.
  What a session may follow goes by the same word: only the session of a person who sees every public project follows topics of GitHub, a team, a meeting or Slack.
  Each heartbeat judges the session's topics again by the rights of its last `list`, so a session whose person now sees only some projects loses those topics at the first heartbeat after that call.
  Whether a copy is mail to a session goes by the subject that its message has in the log, and its project by the subject under which the message was first stored: the listener stores some mail again under the name of the session that gets it.
  No project can name a Slack channel, so a message from Slack belongs to no project, and a session of a member who sees only some projects does not get it.
  Where fan-out could not tell the first subject, only a session that may see every project gets the copy.
  An instruction of the daemon that was stored again is for nobody but the session that its first subject names.
  A refusal stands in the session's record first, then in the log with the notice to the sender, and only then is the number marked as told: until that mark the copy comes again, so the call answers `refused` only once the mark stands, and a repeat writes the same two messages.
  A record takes the number only where it has room for the mark too.

- A replica reads a copy by its number at the leader while fewer than 100,000 newer ones stand in the mailboxes.
  Older copies, all that the chain does not prove, and each one that the leader lacks or cannot read belong to a reader of old copies, and `chains.Old` is the one place where it joins.
  What a replica cannot read it never calls lost; only that reader's answer does.

- After a heartbeat's answer has gone out, the replica looks at most once a minute at what the session is owed, for `envoy_catchup_oldest_owed_seconds`.
  Between two looks it keeps in memory from which number on the mail waits and the oldest copy that it has found there, and nothing else: a replica that starts anew only counts a minute later.
  A copy counts at the second look that finds it, and its age stands still until the next look, since another replica may have heard that it is handled.
  A look reads one copy at the leader whatever its age, for its time alone: the mail that waits for the reader of old copies has to show too.

- The reader of old copies (`internal/catchup/oldmail`) reads through the one consumer that the topology step declares, `catchup-old-mail`, which any of the three servers can lead.
  Two readers would move that consumer under each other, so only the replica that holds the duty `backlog` reads, and only one that has been told how much memory it may use takes that duty.
  Every other one hands a call that needs old mail on to it, by a subject that only the answering login may publish and hear and with the rights of the session's own call in it.
  The replica that reads judges the call as if the session had asked it, and sends the page to the session itself.
  Back comes one word, that it has answered or when to ask again, and never a text; without a word within 5 seconds the session hears when to ask again.
  It goes through the mailboxes once for all sessions that wait, from the lowest number that one of them lacks.
  It resets the consumer only while no pull of its own is open, and takes a copy only if its delivery number is one above the last, beginning with 1 after a reset.
  The first copy that does not fit ends the stretch: that one and all after it are dropped, and the next stretch begins with a reset.
  A place where five stretches in a row have ended so is read once more and taken as it comes, so that a session cannot wait there without end; what the chain does not prove is then read one by one, as everywhere.
  A stretch that ends before the mailboxes do moves the lead to the next server by name, so that each of the three has it in turn.
  A jump in the numbers of the copies means nothing by itself, since the mailboxes end each copy after its own time.
  A server lacks a copy only by proof: it leads the consumer, the consumer is set to that number, the first delivery after that is another copy, and the server has led without a break since before the reset.
  A server whose lead has no start, or that led for only a part of that, counts as not asked.
  So does one that has nothing from that number on.
  A server answers at once behind the last copy that it has, and says that it has none only when the time of the pull is over: 0.3 seconds for a number, and 2 for a stretch.
  So a question asks each server from its lowest number up, the first answer without a copy ends that server's turn, and what it has shown before that still counts.
  A question ends 0.3 seconds before its asker goes, so that what it has found by then still reaches the session.
  A copy is lost without a wait where all three servers have shown that; where one has not been asked it waits for ten minutes.
  A number that was told as missing is asked for once a minute at most, and only when its session asks for mail: a copy that a server brings back goes out again with the time at which it came, and one that all three lack is asked for no more.
  A heartbeat asks no server for it, but while such a number can still come, its answer says `given_again` about once in ten minutes, so that a session without new mail asks for it too.
  Which heartbeat that is follows from the session's id and the clock: each replica names the same one, no store keeps anything for it, and the sessions take turns.

- An end by a move is the last entry of the session's list once more, with `ended` `move` and the number of the change, and it is written over a list, an own end and a handover alike.
  The tool names the entry that it has read, so a list that came in between is never ended unseen, and a repeat of the same change finds its own end and writes nothing.
  Over a handover, the session that reads the mail gets the gap `went_back` first, and its names say by which change each session went back: else it would ask for that mail again.
  The handovers of the sessions that it had replaced stand on, so they lead to it again if it moves over within 72 hours.
  The end never waits for the count of the mail that stays: until fan-out has passed the end and each handover that leads to this session, and wherever something cannot be read or judged, the answer says that the count is not known.

- Four duties of the read service run in one replica at a time, which holds each by a key of its own in `envoy_session_records`.
  It writes the key every 5 seconds and stops its work 8 seconds after the last write that was confirmed; another replica takes the duty once the key has stood still for 10 seconds, so two never work at once.
  `duty.renewal` writes each list again every 6 hours while its session is present, and once more after the session has gone, since what the log and the records hold ends after 72 hours.
  It goes by about the time at which the log took the entry, which the copy holds as `logged_at`: a try that fails writes the copy too, so the time of the copy's own key makes an old list look new.
  That is the log's own time only where the writer has read the entry back, and else the writer's clock from before the write, so no reader may take it for the time that stands in the log.
  Each of its passes also finishes the entries that still stand in a copy as being written after 5 seconds, whatever the age of the list.
  A list that is due and that a pass could not write is the case `list_old` once the log took it more than 48 hours ago.
  A pass ends early, and does not count as a run, once the log has refused or not answered 64 tries since the last entry that it took: the rest would only wait at it, and the next pass begins with the oldest list again.
  What fails at one list alone does not count there, and neither does the silence of another store.
  The duty writes a handover, the entry by which one session reads another's mail, once a day while the reading session is there, or gone with a last entry that still stands.
  The names of the sessions that one replaced, `replaced.<session>`, are written once a day while its own last entry stands, also where that entry is an end.
  `duty.lists` compares every list with the log after the log or the records have a new identity.
  Where the records are older than a handover, it also gives the name of the replaced session back to the session that reads for it, and first has that one read the old mailbox again: a program that has signed in before and named nobody would not look there until its next sign-in.
  `duty.looks` goes once a minute through the open requests for the mail of replaced sessions, `look.<session>`, and hands the mail over once the replaced session is gone.
  A takeover closes the names of the session that it replaces, so that none comes in that it has not taken along.
  Where its handover never came, the duty opens them again before it puts a name in: a minute after the names were last written, which is longer than any takeover runs, if the session's last entry is then anything but a handover, or if it has none.
  `duty.backlog` reads the old mail of all sessions.

- The read service's storage login, `catchup-store`, has these rights on the stores and no others (`natsgrant.CatchupStore`), on each set of NATS servers that it signs in to:

  | Store | What it may read | What it may write |
  | --- | --- | --- |
  | `envoy_presence` | `$JS.API.STREAM.INFO.KV_envoy_presence` and `$JS.API.STREAM.MSG.GET.KV_envoy_presence`, each by its exact name, and the service's own record by a direct get | The presences and the service's own record |
  | `envoy_session_records` | Its state, and single values at the leader | Its keys: a session's copy of its list (`list.<session>`), its record (`session.<session>`) and the names that it replaced (`replaced.<session>`), an open request for its mail (`look.<session>`), and those of the duties (`duty.<name>`, `compare.lists`) |
  | The log, `ENVOY_NOTIFICATIONS` | Its state, single messages at the leader, and through the twelve consumers `catchup-topic-1` to `catchup-topic-12` the messages of a topic | `notifications.envoy.list.*`, `notifications.envoy.deadletter.*.*` and `notifications.envoy.notice.>`. Of those twelve consumers the making, the pull and the deletion |
  | The mailboxes, `ENVOY_MAILBOXES` | Its state, single messages at the leader, and through the one consumer `catchup-old-mail` old messages in a row | No message. Of that consumer the start and the server that leads it, never its making or its end: the topology step makes it (`topology.CatchupOldMail`) |
  | `envoy_fanout`, `envoy_private_projects`, `envoy_transfers` | The state of each, and single values at the leader | Nothing |
  | The CI events, `ENVOY_CI_COPIES` | Single messages at the leader | Nothing |

- The webhook intake receiver (`cmd/intake-receiver`, `internal/intake/`) checks GitHub and Slack webhook signatures.
  It answers after the cloud queue confirms storage.
  Its credentials cover the webhook secrets and publication to Pub/Sub or Simple Queue Service (SQS).
  It uses the listener's body budget (`internal/bodybudget`) and starts through Envoy's service settings table (`internal/serviceboot`).
  It links no listener, broker, CI store, Dispatch or GitHub client code.
  `cmd/intake-receiver/README.md` holds its settings, metrics, logs and lifecycle.
  Its image holds only `envoy-intake-receiver` and its runtime and license files.

- The listener keeps separate in-flight limits for continuous integration (CI) and other webhooks.
  Each reader holds its cloud delivery until its handler finishes, then confirms it or gives it back after a delay.
  The reader uses the listener's current signing secret and invokes the same handler as direct HTTP, so a delivery can wait through a secret rotation.
  Both ingress paths share a record of completed webhook IDs while cloud reading is enabled.
  The record lives for 72 hours in the hub and holds no raw event or signature.

- The role service (`cmd/role-service`) decides who holds each role, keeps a role's messages until its holder confirms them, and tells the sender of each message that ends unread.
  It serves a group of roles once that group's record names it, and until then a listener does: the service passes each send for such a role, and each question who holds it, on to one.
  Each package has one job, and the arrows go one way: the program knows the engine and its stores, both know the rules, and the rules know the wire contracts alone.

  - `rolelease` holds the rules: a claim, a release, a send, who may read and confirm, a wake.
    It gets values and the time, and it returns the next record or a refusal.
    It also holds what the listener and the role service both ask while a group of roles can move.

  - `internal/rolemailbox` keeps the messages of each role, reads them in order, and ends each by a receipt, a refusal or its age.
    It asks the engine who may read and confirm, and what to say of an end, so it knows no lease and no project.

  - `internal/roleservice` is the engine: it answers each call and runs a pass each minute, by reading the records, asking the rules and writing the result.
    It declares the stores that it needs, and its `storetest` holds the fakes and the cases that every store passes.

  - `internal/rolestore` and `internal/rolemailbox/jsstore` are those stores on NATS.
    Of the engine's packages they alone import the NATS client.

  - `internal/roleservice/server` is the program: the endpoints, the two connections to each set of NATS servers, and what it passes on to a listener.
    While `bus.HubGate` refuses a server of `NATS_URLS`, it is not ready, answers `unavailable` once it has started, and runs no pass.
    While the gate refuses a server of `NATIVE_NATS_URLS`, it is not ready either, and once it has started it goes on without those servers.

  A caller is one that the NATS auth callout proved, and it has one address for a role, whichever side serves it: the interface `server.Sender` decides that for each send.
  A request comes in on `envoy.roles.v1.send.<kind>.<identity>[.<context>]`, which the callout lets only that caller publish.
  Its answer goes out only under `_INBOX_envoy.<kind>.<identity>[.<context>].roles.`, for a listener `_INBOX_envoy.listener.<identity>.roles.<context>.`, which nothing else uses: Dispatch's outbox counts any message elsewhere in its inbox as the stream's confirmation of a write.
  The hand-over is one NATS request, which the grants let only this service publish and only an all-project listener take.
  It carries the caller's envelope unchanged and the caller that the service verified, and the listener answers it with the status and body of its own publish route, except where a caller of the service would act wrongly on them.
  A refusal is `503`, `maybe_stored`, where a try of the send may be stored, because a caller that hears a refusal sends the message elsewhere or under a new id.
  A message that is not kept for want of a source session has the code `role_not_kept`.
  A daemon's hand-over keeps no new copy: with no live holder it answers a kept match or refuses.
  A failed read of that kept lane is unfinished, not evidence that the message was not stored.
  The listener decides everything else about a send that it is handed as if that caller had called its route, so a message's id, its kept copy, the sender's budget, the refusal for a private project, the notices and the wake have one owner; Dispatch's message alone is stored as Dispatch sent it.
  Of such a send the service records nothing, because the stream already drops a repeat of the same id: where no answer comes, the caller repeats the send under that id, and a second record could only disagree with the stream.
  Any number of its processes serve side by side: they share nothing but the stores, where each write names the revision that it was decided on.
  It is ready once it has opened its stores and NATS has its subscriptions, with or without a listener, since the two can start in any order.
  Of the stores on the servers of `NATIVE_NATS_URLS` it waits only for one that is missing or unfit, and not for servers that are away.
  `cmd/role-service/README.md` holds its settings, the order of a move to it and back, its answers, metrics, logs and stop.

- `internal/fanout` holds the parts of fan-out, which copies each message of the notification log into the mailboxes of the sessions that it is for.
  `route` decides the recipients, `internal/visible` what each of them may see, and `internal/copyform` the copy's id and body.
  A message that a listener handed over is judged by the name that it was first published on too, and one that does not tell that name goes only to a session that may see every project.
  `logread` reads the log in order, `copywrite` writes the conditional copies, and `state` keeps the rows, marks, places, claims, notes and loss values and says what a list entry changes in a row.
  `owner` claims the slices of one process and ends those of a dead one, and `followers` answers who follows a topic.
  `slice` runs one slice under one claim: what a takeover reads and proves before the first copy, then the copies, the rows and the log place.
  `look` says whether the log and the mailboxes still hold what fan-out knows from its own work, and `signkey` judges the note with which a confirmed loss stops every slice.
  `oldlog` gives the sessions that are behind their mail, beside the slice's main reading.
  `notice` wakes absent sessions, and `metrics` serves how late each slice is, why one stands still and which faults it met.
  `service` is the shell around them: it alone signs in, opens the connections to the servers of the log and of the mailboxes, and judges each one before anything is stored through it.
  A connection counts only once the build of its server is permitted and the server has said when its login ends, and nothing judged on one connection counts on the next.
  The storing connections of both sets of servers stand and end together, so no slice reads through one login and writes through another that is over.
  A slice outlives its connections: it keeps its owner key, and moves to the next ones once that key is read through them.
  A note of a lost message stops every slice, and only the operator's `envoy-infra fanout sign` removes it, by the judgement in `signkey`.
  `cmd/fanout` is the program, which runs the shell with the slices of `slice`.
  Its `README.md` holds its settings, logins, health, metrics and stop.
  Copies of one session stay ordered while unrelated sessions proceed independently.
  A higher number in a mailbox never proves that a message was served: only the message's own copy for that stay does, under whatever log identity it stands, or a gap of the same stay and log that covers it.
  A `project_removed` word is proved by its own id alone, and one that is missing is written behind whatever stands, so the newest entry of a mailbox can name a lower number than an earlier one.
  A copy that the server refuses for good holds its session: nothing more is written for it until the caller has established its state again.
  A newest entry that stands and that nobody can read holds nothing: the next copy goes behind it, and a gap tells the session.
  Once an entry of another log stands in a mailbox, a process writes behind it only while the session is still its own, because two log identities do not say which log is the later one.
  Its test harness replays eight slices, each under its own owner claim, without a service shell; the full-day pace proof runs separately under measured CPU and memory limits.

- The role service checks a send before any `server.Sender` sees it: the authority against the subject, the source against the caller, and that the publication id names the envelope's one message.
  A Dispatch states the source `dispatch` and every other caller `agent`, so no agent writes to a role as a person or as another publisher.
  The service and the listener both read the envelope's members under their exact names (`listenerwire.DecodeEnvelope`, and `native.StatedEnvelope` for the text that the engine keeps): Go's decoder takes a member in another case too and TypeScript's does not, so one envelope could else name two senders.
  A fault of the authority is a refusal and a fault of the message is an error, because a sender takes an error as final: a wrong setting or an older program is at fault for every message at once, and each of them is good once that is corrected.
  Where a listener sends for a caller that cannot be read, its message is judged as a session's.
  A listener's send for nobody, for Dispatch or for an operator is refused before its message is judged, because no other message makes it right.
  So is every call for a daemon whose name is not the token of its one project: the service takes the address of a daemon's notice from that name, so another name would reach another project's daemon.

- `eventline` holds the form and the writer of the traffic measurement's event lines: one structured line on standard error for each event that the measurement counts.
  The lines of a process are numbered in one sequence, so a lost line shows as a gap, and a write never waits for standard error.
  It sits at the module's root, where the daemon, another Go module, can import it, and the one package of this module that it imports, `internal/logging`, imports the standard library and `internal/credentialform`, which imports the standard library alone.
  The measurement's query files, which read those lines, are in `docs/queries/`.

- Project and issue key grammar is authored in the TypeScript contracts and generated into the import-free `internal/contracts/keyshape` leaf.
  The pull-request text reader and Dispatch's text and SQL readers compose their existing matching boundaries from that leaf without importing contracts normalization.

- Dispatch's Go and web code writes no issue-key pattern and no UTF-16 arithmetic of its own, so a key or an offset means the same on every surface.
  The shared forms are `internal/contracts/keyshape`, `internal/dispatch/text` and `@legion/contracts`, and `internal/textcheck` refuses a copy outside them in each written form that its test lists.

- `dispatchlog` reads the log lines of Dispatch's server in each form that a build of it writes: slog's text, slog's JSON and the JSON that Cloud Logging reads.
  The daemon's tests and the tools of this module share it, so it sits at the module's root too, and it imports no package of this module.

- `internal/redact/credentials` finds the credentials in a text that a writer publishes or records: the result lines that Dispatch answers for a check, a recorded result's and ci's (`internal/dispatch/api/core/checkkit`), and the command that a release of the secrets broker records (`internal/cipher/requests`).
  It runs gitleaks' default rules and the rules of its own `credentials.toml` through the gitleaks engine, and reads curl's options in Go, so it also finds a secret of no fixed form, such as a password in a URL, a value assigned to a name that holds a secret or a curl cookie.
  That costs about the findings times the text, so it reads at most the first 4 KiB of a text (`ScanBytes`) and hides the rest.
  `internal/credentialform` differs in what it finds and where it runs: it holds the fixed forms of the tokens that Legion and its vendors issue, imports the standard library alone, and masks them in each line of the listener's, Dispatch's and the broker's logs, at a cost that every line can bear.
  It cannot find a secret that no form names, so each writer that runs the detector applies both.

- The secrets broker (`cmd/cipherd`) is a product of its own; `agent-secrets` (`cmd/cipher`) is its client.
  Dispatch's code in `cmd/dispatch`, `internal/dispatch` and `dispatchwire` imports Cipher only through the public `cipher*` packages at this module's root, never through `internal/cipher`, `internal/cipherclient` or `internal/ciphertoken`.
  Its tests import neither `ciphertest` nor a package of the broker's server.
  They use `cipherfake` for the broker's approver routes, its token endpoint and the note that it takes of a lost box, and the tests of issue creation and of two builds side by side run the compiled `cmd/cipherd`.
  The one test of Dispatch's that runs the broker itself beside the listener's program is `internal/lossdispatchtest/losshttp`, outside those folders.
  Those three internal Cipher packages import no package of Dispatch, except the wire types in `dispatchwire`.
  `internal/cipherclient` signs its session proofs with `internal/cipher/sessionproof`, and the broker checks them with `internal/cipher/proof`, so Dispatch, which links the first, does not link the broker's check.
  Access-token issuance, stored expiry, advertised lifetime, validation and introspection share wall time by default.
  A fixture can select one semantic access-lifecycle clock across those owners without moving proof time, unrelated grant lifetimes, database maintenance or I/O cancellation.
  Existing policy, acting-machine admission and subject-token bounds remain separate and apply before the token is stored.
  A listener fixture advances its selected lifecycle clock only between completed signed calls and socket checks, with instance-qualified observations; an abandoned check makes further advancement unsafe.

- `envoy-admin` reports session mail, asks the read service to give handled mail again or to repair a wrong place, and moves a session to the native path and back.
  For session mail it reaches no store and changes no rights: the read service answers, and the hub's grant for the operator bounds what it may ask.
  `internal/sessionmail` alone says whether a request may have taken effect, since only the code that sends it knows whether it went out.
  Its answer types hold no message text, topic or sender, so an unknown answer field cannot reach output.
  `deploy/session-mail.md` gives the operator's commands and the alarm and restore procedures.

- A move of a session to the native path (`envoy-admin session move`) runs in steps, and each step stands in the session's record of moves before the command acts on it.
  A run that is cut, or whose write or request comes through late, leaves the session on one side or in an open move that the next run ends: a write names the revision that it read, and a request for a path names the move and the link of the path that it leaves.
  The record is the one order for who serves the session: the command alone writes it, and a listener asks it before each act (`internal/sessionpath`).
  While a move is open nobody serves the session, and its mail is kept.
  A relay of the session that runs when the move begins ends a moment after its listener has heard of the move, and can bring a message until then, also after that listener has refused a registration.
  The command reads the place only after the old logins have ended, and from what the server has confirmed, so the new path brings each message that the relay did not get confirmed.
  The record permits the listener to delete the old consumer only after it holds the place and the topics, and from then on the move goes only forward.
  A record that holds a part of a way back to the old path has a version of its own (`native.Transfer.Version`).
  The read service takes both versions: it goes by where the new path begins, with which topics, and since when that place has been known.
  The listener and the command take both versions too: where the record brings a session back, its place and its topics count, and none that the listener holds from before.
  The command never takes silence for an answer: where the sign-in service has not said which path it stores, the output says so, and the move stays open.
  A run that ends without a result speaks from the stored record, which it reads once more: a later run can have ended the move, and a write without an answer can still go through.
  `internal/sessionmove` holds the steps and every word of the output, and imports no network package, so its tests cut a run at each call; `internal/sessionmove/live` reads the hub and asks the sign-in service.

- `envoy-admin session move` reads the old side's place and topics from the listener's stores by the tool's own login (`natsgrant.SessionMove`), and a listener deletes the consumer.
  That login may also list the keys of the sessions that the listeners know, so that a repair can go through all of them.
  The place is the last message that the server has confirmed for the session.
  With three copies of the log, a server also counts messages that it passed over without a delivery, so a message on the session's topics that is newer than the last delivery and not after that place puts the place right before itself.
  The session's topics are here those of the consumer and the filters that a listener would make from the stored ones that the new path takes: a listener stores a topic also while the create of the consumer still runs without it.
  A place past the end of the log is none: a log with one copy that is lost starts again at 1, under the same consumer.
  Where the consumer owes nothing, it is the log's last number, since the confirmed one can lie below the log's first message.
  That holds only while the listener saw the session within 69 hours: the log drops a message after 72, a dropped one no longer counts as owed, and the stored time can be 2 hours late.
  The consumer's count comes from its server's copy of the log, so the command also reads the last message on each topic at the leader.
  A server that looks for a time passes over a part of the log that it cannot load and says nothing of it, so the command finds a time by the numbers of messages, and a message that the log lists and does not return is an error.
  A listener's sweep deletes the consumer of a session that has no registration entry and notes its place, and the move then takes the place from that note.
  The tests in `internal/sessionmove/live` store such sessions by hand, so their listener sweeps once in 24 hours.
  A listener that restarts a delivery deletes the consumer and makes it anew within 10 seconds, so before the command closes a move on the old path, it takes a consumer for gone only after a second look 15 seconds later.
  After the permission it likewise takes the consumer for gone only after two looks, and where the listener does not take the consumer for the session's own, the progress names the cause.
  A dry run finds a missing right to the records by a write that names another stream than its own, which the server refuses before it stores anything.
  It counts and names topics, and prints no message text and no text of a refusal that it did not write itself.
  `deploy/session-move.md` is the operator's page.

- A way back of a session to the old path (`envoy-admin session move --to legacy`) asks the new side for what it needs (`sessionmove.NewSide`).
  `live.Hub.NewSide` reads the stores with the read service's own code (`internal/catchup/stores`), each at its leader.
  The log, the records of moves and the old side stand at `--servers`; fan-out's places, the session's record and the read service stand at `--native-servers` where the native path has servers of its own.
  Those servers may be down when the command starts: it connects to them in the background, and each request fails until they answer.
  The read service alone writes the end of the session's list, and the tool asks it for that end over the hub (`native.CatchupMoveEndPrefix`).
  Where fan-out has drawn no value for the log as it stands, or its store does not give one, only the stream's identity is known, and no number counts as proven under it.
  It goes only forward from the change of the path on, since turning round would lead to a side that cannot deliver.
  A program that is connected on the native path stays served there until its login ends, and then nobody serves the session until the record closes.

- After a way back the old side begins after the last message that the session has finished, and never after fan-out's second look at the log: a message that the first look missed would otherwise reach nobody.
  Where fan-out is behind for the session, its mark bounds the place too: a later copy does not prove that each message before it was copied.
  Two places alone can put it later, since what lies before them is not for this stay: where the stay began, and the session's last sign-in over a handover.
  Fan-out's place is read first and the session's list last, so no message that is copied between two reads is passed over.
  While fan-out has not reached the session's newest list, mail can wait on a topic that the list no longer names, so the operator and the agent hear of unread mail.
  The log alone says where the old side may begin, so no way back starts while the log cannot be read, and an open one waits for it without limit.
  The other stores of the native path hold an open one for 15 minutes, and then the place is unknown and the agent hears of a gap.
  A session without a list then begins where the stay did, if fan-out's store answers and the log still holds everything that it has stored since the stay began.
  Else the list can have left the log, and nobody knows which topics the session followed last.
  The place is then unknown with the reason `no_list`, the topics are those from before the stay, and the operator and the agent are told.
  The old path brings no session a topic that reaches a private subject other than the session's own, and the native path takes one such as `notifications.>`.
  The record keeps such a topic, the listener leaves it out of the session's row, and the command and the listener's letter name it by the same rule (`bus.ReachesPrivateStreamSubject`).
  While another session gets the session's mail, the old side serves only after the end of the session's list, however long that takes, since its place is the end's own.
  The log alone says whether that end stands, so a read service that is down holds no session whose end it has written.
  In every other case an end that the read service does not write within a minute stays owed in the closed record, and the same command asks for it again.
  Once the old consumer stands, the command compares what fan-out read last with the log: from then on that consumer brings each message, so no later look can find another gap.
  Of the losses of the log's end only the last one is known, so a number that stands without the log's full name counts only if the log has lost nothing since: else the place is unknown.
  If fan-out's store does not answer at the close, the message at the place must still have the time of before the last step.
  When all else is done, and at each later run, the command looks whether the list has still ended: a log that has lost the end would give the session's mail to another session again, beside the old side.

- A session that has gone back can move to the native path again, as often as the operator wants.
  A move that turns round begins no new stay on the old side: its change names the stay that goes on, and the listener's consumer, its note and its letter to the agent count by that number (`native.TransferChange.Stay`).
  Where neither the consumer nor the note bears that number, the place is that of the record: no program of the session has been connected since it went back, or the note has expired since.
  The session's row of topics says by its own number whether the listener has taken the record's topics over, and only until then the record's topics count: a topic that the agent took up on the old side since stands in the row alone.
  What the listener has not told the agent of the way back goes along as one loss, since nobody on the native path would tell it.

- The native client (`nativeclient`) is a library: a Go program that contains it takes part in Envoy as an agent's session does, holds roles and gets their mail and the session's own.
  Its fault runs are a file of `packages/contracts` (`fixtures/envoy-native/role-mail-runs.json`), so a library in another language can be held to the same rules.
  It reaches the role service and the read service by requests of the contracts in `listenerwire/native`, and imports no code of a server.
  To its host it is one interface, `Host`, which a session with mail of its own widens to `SessionMailHost`: the library says what came and what became of a role, and the host alone shows, records and decides.
  Three programs contain it: the delivery probe (`cmd/envoy-probe`) and `envoy-follow`, each for a session with no role, and the load driver of the fan-out harness (`internal/fanout/fanouttest/cmd/driver`), for the sessions of a load run.
  The library's Bazel target names each package that may contain it.

- `envoy-follow` (`cmd/envoy-follow`) follows topics for a program that runs beside it, and hands the program each message by a POST on the same machine.
  To Envoy a program is a session with no role: its list of topics, its place in them and its mail lie with fan-out and the read service, and its name begins with `program_`.
  The command knows Envoy through `nativeclient` alone and holds no rule on topics, so what the read service answers says which topics count.
  It keeps nothing on a disk, and confirms a message or a gap to Envoy only once the program has answered its POST with a 2xx status.
  Of two copies of one program only the one that started last works, as the read service's answers to their heartbeats say.
  The older one confirms nothing and leaves the list of topics alone, since both share one place and one list: what it confirms never reaches the newer one.
  It goes on once it hears that the newer one has ended, and ends after ten minutes, also while the read service is away.
  A copy that has heard of no newer one hands on messages of its own topics without an answer.
  A gap or a message of another topic waits for an answer, and holds up what stands behind it.
  An end of a topic that the older copy sent just before the newer one started can reach the list after the newer one's: the newer one follows the topic again by itself, and no gap names the messages in between.
  It makes no consumer of its own on the log: a private project's messages stand on the same topics as all others, and NATS checks a denied topic when a message is sent live and not when a consumer hands out a stored one.
  It is a program of its own beside `envoy`, since `envoy topic follow` already means an agent's own topics.

- `event-jobs code-survival` runs apart from the servers, reads GitHub pull request facts through the event store's scoped views, and from GitHub where the store lacks them, and writes counts from a replay of the default branch, not its patches.

- The Actions refusal collector runs as one process outside the Dispatch server and uses the event store's public jobs and pull request check views.
  One SQLite ledger records the job reservation before the request and the log read outcome afterward.
  `event-jobs scan-actions-log` classifies the downloaded bytes on standard input and returns records to the hourly refusal census without a credential or network request.

- `event-jobs git-facts`, in the same binary, also runs apart from the servers.
  It keeps a clone of each listed repository and writes default-branch commits, forward merges, conflicts, review fixes and approvals.
  Git fetches no object from one object format into another, so a run reads its origin's format before it fetches: it replaces a kept clone of another format and refuses an origin that names no ref.
  After a repository's first run, it reads pull request facts from the event store alone.
  `event-jobs merge-proofs-job` replaces a kept clone of another object format in the same way, and takes the format from the commit that its walk starts after.

- `event-jobs merge-proofs-job` alone writes `events.git_merge_proofs`.
  It compares first-parent commits of each bound default branch through the tip of its last successful `git-facts` run.
  Start from the recorded branch tip immediately before the repository's earliest active registry start.
  Use `walk_from_exclusive` for one repository or `walk_from_exclusive_by_repository_id` for a selection with several repository IDs.
  Before confirming or resending saved rows, the writer refuses an anchor that skips a known merge in the registered period or skips a merge whose time is unknown.
  For each first-parent comparison, the journal walk confirms one proof row and then advances, or stops at that comparison.
  A disk-full failure stops the run before the comparison advances the journal.
  See `TestMergeProofsJobWritesInFrontierOrder` and `TestMergeProofsJobDiskFullKeepsPendingMerge` in [writer tests](cmd/event-jobs/mergeproofsjob_test.go).
  The numeric GitHub repository ID identifies the clone and the journal across project registrations.
  The scoped registration and credential must authorize the current project, repository and default ref.
  See `TestMergeProofsJobKeepsRepositoryStateAcrossProjects` in the [remapping test](cmd/event-jobs/mergeproofsjob_remap_test.go).
  If a rename leaves proof rows under the previous name for that ID, the writer stops until the stored name and binding agree.
  See `TestMergeProofsJobRefusesRenamedRepositoryWithExistingProofRows` in [writer precondition tests](cmd/event-jobs/mergeproofsjob_precondition_test.go).
  The writer pairs renames before selecting changes with a `.lean` or `.v` path on either side, reads Lean declarations after elaboration in the pinned environment, and records Rocq sides as unread.
  A missing side or an unread count is null.
  A readable side retains its count and declarations when the other side is unread.
  The row's evidence is `declarations_complete`, `declarations_incomplete` or `no_lean_or_rocq_file`.
  An incomplete comparison can have an empty file array when Git cannot read the diff.
  Attribution matches merged closes by repository ID and merge commit.
  Only `matched` attribution carries a pull request number.
  ClickHouse selects the newest `run_at` for each merge.
  The writer assigns a strictly later version to changed proof content or attribution.
  Keep retry attempts on the work volume.
  Reconcile saved writes through sequential ClickHouse `FINAL` reads and use the same commit token for a byte-identical replay.
  The [live writer test](cmd/event-jobs/mergeproofsjob_live_test.go) counts physical rows before compaction to verify byte-identical replay.
  If the visible row at a pending version has different content, the writer stops.
  The publisher withholds an affected comparison when it detects a tie.
  Storage can collapse a tie before either check sees it, so the writer prevents ties between different payloads.
  See `TestMergeProofsRunAtStrictlyGreater`, `TestMergeProofsJobReplaysSavedPayloadAfterUncertainInsert` and `TestMergeProofsJobHoldsOnCompetingPendingVersion` in the writer tests.
  Resolve pending comparisons under their original pins.
  When a result from earlier pins is already visible, the writer records completion and schedules a fresh comparison.
  An attribution-only write can replay unchanged across a pin change.

- The audit reader (`cmd/audit-reader`, `internal/auditreader`) runs apart from the servers and stores nothing: it subscribes to the hub's JetStream audit events under a callout kind of its own and writes a line for each answer to a stream's create, update, delete or restore, with who asked and whether that client is one of the makers its deployment lists.
  It also writes one for each other request that the hub answers with "stream not found", with the store and who asked for it, since a server that asks once for a store that nobody made says nothing more; a `STREAM.MSG.GET` and an answer with no subject give none.
  The hub keeps no audit event, so an event published while the reader is away is lost.
  The reader counts the events that it loses for one subscription, so it makes one: where streams stand in several accounts, each passes its events on to the reader's account, and one wildcard (`--audit-subject`) takes them all.
  Only an event that it heard makes the reader ready and a minute count, so on a hub that nobody else asks for anything it makes a request of its own (`--ask-account-info`).
  From its first whole minute of reading on, a span in which a running reader did not read shows in a gap line, a heartbeat that counts nothing, or an omitted coverage heartbeat whose failed connection fence is logged, within the two limits its README names:
  seconds at a gap's start, after a new subscription or at a handover for a running reader, and at most the 10 seconds at the end of a killed or stopped reader's last counted minute.
  Before that minute, in the minute in which a reader dies and while no process runs, a span shows only as missing heartbeats.
  Three losses inside the hub show in no line and lie outside both limits: the events that a broken route between two servers hides, one that a route or a server's publication queue still holds when the reader's subscription ends, unless another of its subscriptions receives it, and one that is lost with that route or server.
  Its lines are an interface under a schema name, which a deployment's alert policies and checks match: `cmd/audit-reader/README.md` is their one description, a change of a kind's keys changes the name, and a new kind keeps it, so whoever reads the lines selects by kind.
  `internal/jsaudit` says which audit events answer a write of a stream and which name a stream that the hub lacks, for any reader of those events.
  Its harness links nats-server and stays out of the image.

- A coverage heartbeat accounts the messages that preceded a PONG of the current connection, asked for after the minute, and those of a connection that a handover retired; an independent close before retirement writes its genuine gap instead, before the heartbeat where that gap starts before the minute ends.
  Every subscription contributes available events and drops from before confirmation through final disposal, including failed confirmation; its lack of a coverage-proof obligation does not exempt accounting.
  The reader owns a subscription before it can deliver, and a replacement's remote confirmation never holds ordinary readiness or accounting.
  Final accounting uses the unmodified client's subscription count and overflow-status history; only uncertain overflow permits a conservative received-minus-taken-minus-queued bound after count access ends.
  A rising bound spoils every still-undecided minute since the last successful sample, including time elapsed before the actual observation; neither a failed read nor a successful one taken while an ended minute is undecided moves that interval's start.
  A proved no-new-overflow close adds no drop; its excluded discards must fit the README's five cases and its loss limits.
  The fifth case covers an independent current-connection miss of the same event under an accepted loss, never a replacement-caused miss or a longer unreported span.
  A failed terminal fence leaves each minute unproved through final event and drop accounting and connection close, including a minute entered while that work waits.
  Its diagnostics name only minutes for which that connection owed a proof; a replacement owes one from just before the retired connection's subscription stops, so no span between the two is left unproved.
  This fence establishes the connection's preceding message prefix, not global publication or route completeness, and does not assume synchronized server and reader clocks.
  Duplicate protection for a completed overlap ends only after each surviving connection accounts its own proved or closed prefix; it collects no later unique IDs.
  Only a live, settled event with a readable answer qualifies a connection for reading; its delivery ID still contributes to overlap comparison when its answer cannot be read.
  Earned reading intervals survive a later independent close or terminal drain, even when output blocks before reconciliation.
  A failed fence clears readiness and can leave both healthy-hub replicas unready, with the stop alert reporting unestablished coverage and a rollout unable to complete.

- Renewal uses the observed admission interval and JWT expiry precision to schedule conservatively early, and applies a limiting-token condition to the credential actually presented.
  The earliest user end includes the shortest draw the auth service can give it, so the reader keeps its five-minute renewal margin even with that draw.
  Reading a token never holds the reader's loop, because a token source has no cancellation and one that does not answer would otherwise stop reading, heartbeats and readiness.
  At most one such read is outstanding, also after a close or a lame-duck notice, and stopping does not wait for it.
  The loop judges the token against the connection that is current when the read ends, and an overlap starts only once it accepts that token for a dial.

### The Dispatch server

- `cmd/dispatch` builds `envoy-dispatch`: the API, document rooms, sign-in, the GitHub read proxy and the web app's build (`packages/dispatch/ARCHITECTURE.md`).
  HTTP application assembly owns the router and the dashboard assets it mounts, alongside the startup and release code that uses them.
  Platform owns reusable routing primitives, not the application assembly or its domain dependencies.
  Every page carries a policy that the browser enforces, and each file that a worker can start from carries one of its own (`internal/dispatch/routes/page_headers.go`).
  It names the build's files at the request's `Host`; if a proxy substitutes another host that a policy can name, the browser refuses the page's own scripts and the page stays empty.
  Where a policy cannot name the host, two enforced policies intersect same-origin access with the build's script and worker paths, so the fallback does not admit an upload.
  Wildcard matching of IP addresses is supported by Chromium, Firefox and WebKit but not promised by [CSP's host-matching rule](https://w3c.github.io/webappsec-csp/#match-hosts); a stricter browser refuses the build instead of admitting uploads.
  An answer to a form that the browser sends by itself redirects to no other site, which `form-action 'self'` would refuse: it is a page that goes on (`writeOnwardPage`).

- One binary runs as roles: `DISPATCH_ROLES` names `api`, `rooms` and `worker`, or `all`, the default, which runs all three.
  `api` serves every route but the document socket, `rooms` serves the document socket, and `worker` runs the background loops that work for the whole fleet; every role takes part in room sync over a NATS connection of its own for document rooms, and serves its health and metrics routes.
  `api` also works on the queued command-bar runs that change issues: each read and write that a run makes for the person who started it goes through the route table as that person, and only `api` has that table.
  The job table (`cmd/dispatch/roles.go`) is where each job's roles are decided, and the pool table (`internal/dispatch/store/role_pools.go`) is where each pool's are.
  A process reserves only its roles' lease callers and opens only their pools, and it refuses to start when its reservations differ from what its roles declare or a pool size is below its floor.
  The keyword fill, the BM25 counts fill and the fill of the files stored before the process started run in `worker` and pause on the load of the whole database: how many other clients are in a transaction, without the sessions that write no row (`store.WritingClientBackend`).

- A whole-document Markdown upload uses one block alignment for id carry and anchor placement, so the identity a reference follows and the block that stands for a commented one come from the same comparison.
  It compares both texts as their Markdown reads back, so typed text that Markdown writes otherwise, such as a bare web address or a line break at the end of a paragraph, counts as unchanged.
  Completed strict comparisons choose ids deterministically; a comment needs agreement across its deciding readings.
  Two changed neighbours can each stand in the other's place, so such readings never agree, and past its bound the comparison decides nothing for the blocks that are left.
  Where a comment's mark lies inside one block and no block stands for that one, for whatever reason, a second comparison looks for it by its words, and no block id moves with what it finds.
  The one uploaded block left that holds the comment's quote stands in if the two share more than half of their words and neither has another block as alike that can hold the mark.
  A live block that is as alike and has its own block in the upload refuses nothing where the comment's block keeps its position: in both texts the next unchanged block above it is the same one, with as many blocks between, and so is the next one below.
  An old block that has its own uploaded block, unchanged or with more than half of the words in common, is in the way only if it also shares at least three quarters as many words with the block that would stand in as the commented one does.
  A second such block that holds the quote leaves the comment an orphan, and so does the end of that comparison's own budget.
  A changed block that stands by its place alone, with half of the words or less, keeps the comment only if no other uploaded block with the quote shares more than half of them; a block that stands unchanged for another live one, or reads exactly as one, does not count.
  When a matched span changes, its marked text must occur exactly once in each span, at the marked range in the live span, without Markdown interpretation.
  Where the uploaded span does not hold that text, the stored quote stands in for it if the uploaded span holds it exactly once and the live span holds it nowhere outside the mark; an inserted suggestion has no such second try.
  The document service reads the parse's stand-ins rather than aligning again, so one work budget covers both operations; the comparison by words has a budget of its own.
  Each step of the search is charged to that budget before it is built, so an upload's alignment stops at its share instead of after the work that passes it.
  The trees are cut into parts only where no best reading crosses the cut, so the parts aligned apart give the readings of the whole.
  Past a part's share, a block unique by whole content keeps its id, one unique by written content keeps its comment place, and a fallback carries other ids through the original recursive positional pairing, then by the common ends of each run between two unique blocks that keep their order, where it moves a repeated leaf's id onto its block only to keep one more id of that content, without granting stand-ins.
  Reservations prevent conflicting assignments without changing that traversal, and an unfinished free-order comparison preserves completed strict ids.
  Before any reading is ranked, each top-level block of the unchanged start and end the two texts share is paired at its place when no copy of its written content lies between them, so such a certain comment place holds at every budget.
  In a part of paragraphs, headings and code blocks under one matched parent, an unchanged block stands in wherever its pair lies in every longest common subsequence of the two child lists, a step that decides stand-ins only.
  An unfinished comparison can orphan a comment whose place is not certain and that a complete comparison would keep; each upload logs that count separately from anchors whose text it deleted.

- An upload treats a heading whose id an open page set as it treats the same heading without that id, because Markdown has no place for it.
  Where the heading continues, it keeps both its block id, on which references and comments rest, and the page's id, which the next open page would otherwise write again.

- The Markdown that proved that an upload reads back is the text that is stored, also where the document holds the marks of open comments, questions or suggestions, which Markdown does not show.
  Where the upload writes what the server owns, such as a question's state or the span of a comment, the document is written again without it.
  Where the document is too large with its image links, it is written again without them.

- A peer can write a copy of marked text with its mark, so one mark can cover several places.
  `pmdoc.PlaceFinder` gives the one place of a comment, a suggestion or an ask, or none, from the marked text, the row's quote, the block that the row names and the row's record of torn words.
  Where only other blocks hold the quote, the marked text of the named block is the place if it and the quote share more than half of the words of each.
  A comment's own words can also stand in several places, as after a paragraph is written between two commented ones, and a stored quote can hold the first of them alone.
  So only marked text that is the quote, letter by letter, is a copy: a mark taken off wrongly does not come back, and one left on a copy can still be taken off later.
  Where several marked texts hold the quote and the named block does not decide between them, the text does not show which one is the copy, so all keep the mark.
  Other marked text stands beside the place and keeps the mark, and where marked text holds the quote, the row then keeps its quote and its block.
  It also keeps its quote where the new one would be that of a text beside the place, which the next settlement would take for a copy.
  Where the words of a comment are torn apart and only some of them stay in the block that the row names, those become its quote, and the row records beside its anchor each block that holds words of it, with those words (`torn_parts`).
  Marked text that stands in a recorded block or reads as the recorded words is a part of the comment, and the parts that stand directly beside each other are its place, so the comment stands on all its words again once they are together, also where they changed meanwhile.
  The row has to record it because the text does not show it: marked text beside a place can be another part of the comment or a changed copy.
  The id tells them apart, since an edit keeps the id of a block and a pasted block gets a new one, and the words find a part that an upload or a list gave another block.
  Where neither holds, the text stays out: it keeps its mark beside the place, and the accept of a suggestion is refused.
  The record goes only in the write that brings the parts together in the quote, so a write that leaves the quote alone, or a deletion that an undo takes back, does not lose it.
  No answer of the API and no event shows it, and a change of the record alone is told in no event.
  A comment can stand on several table cells, and then it names the block that holds them all, the row or the table.
  A stretch of text never crosses the border of a table cell and holds nothing of the front matter.
  A mark on front matter counts for no comment, since no page and no write of the API puts one there.
  A stretch over several paragraphs begins and ends in one that holds marked words of the comment.
  Where its last word has no mark, nothing but closing punctuation stands between that word and the next white space, before a first word nothing but opening punctuation, and no hard line break stands between such a word and the marked ones.
  Otherwise the "sky" of "skyline" or "sky-high", or one on the next line, would be read for the deleted "sky" of a comment on "blue sky", and an accept would remove it.
  While other words of the comment are marked outside such a stretch, it holds no paragraph without the mark: a copy of one commented paragraph between two of them is not part of the comment.

- A settlement, an upload, an accept, and an issue's close all ask `pmdoc.PlaceFinder`, so they agree on the place of a comment.
  An upload asks it for all but an inserted suggestion, which has no single place.
  It takes a marked piece of the quote for the whole quote around it, because the browser editor takes the mark off words that are cut and pasted back into a comment.
  A settlement decides on the text before it repairs the block ids: it takes the mark off each copy, and where there is no place it takes off every mark and the row becomes an orphan.
  It leaves an inserted suggestion on all its marks, because a reject finds the parts to remove by them.
  It leaves the row of a decided suggestion where the decision left it, but for the id of a block that is gone, and takes off a mark of it that comes back.
  A resolved comment or an answered ask becomes an orphan only where no mark of it is left and the block that its row names is gone or no longer holds its quote, because an upload takes the marks of closed rows off text that still stands.
  No event tells that where nothing but the flag changes: else the first settlement of each old document would write a line of activity for each of its closed rows.
  So an answer for a past time leaves the flag of such a comment out until the comment's next event, and gives an ask as no orphan.
  A direct call of the API can put two rows on one mark.
  A row whose own words are gone takes no words of another row of the mark, also where its quote holds them or is a part of them, so each row ends on its own words or as an orphan.
  While one of them has no place, a settlement takes that mark off no text, and an accept leaves the places of all of its rows undecided, so neither moves a row to the other's paragraph.
  The accept of a replace or a delete is always refused where something stands between the marked words that no quote shows: a picture, a footnote reference, HTML, a divider or a typed block without text.
  Where text without the mark stands there, it is refused unless all the text from the first marked word to the last is the quote.
  So the row's quote holds the marked words alone: with words pasted between them, the next accept would else remove those too.
  It is refused too where marked text stands beside the place, so it never replaces one part of the suggestion's words and leaves the others.
  The text that an accept writes takes each other mark that stands on all the words with the suggestion's mark, so a word of the quote that lost its marks drops no comment.
  The reject of an insert leaves the same things in the document.
  A settlement that writes no version leaves every quote as it is, so words that lost their mark and stand in the text again are still part of it.
  A document that is stored with a mark on several places is settled before the first edit that a page sends to its room, and an agent's edit takes such marks off in its own transaction.
  The tokens that a caller names are compared with the document as the caller could read it, before those marks come off.
  A refusal and the answer of an edit that changes nothing name tokens of that same document, because both put the marks back, and any other token would refuse the next edit.
  A read, and a page that only opens the document, changes nothing.
  Where an agent's open write keeps that settlement from a page's edit, the page's next edit asks for it again.

- An upload asks `pmdoc.PlaceFinder` once for the place of each row, in the live document, before it looks for the block that stands in, and it marks the whole quote again.
  Words without the mark that stand inside the place get none, unless they are in the quote too: an accept would else remove words that the suggestion never showed.
  An upload looks for the text beside the place by the words of that text alone.
  Where the whole place is not found, and unmarked words stand inside it or text beside it, it looks for each marked piece of it in its own block, so a comment around a code block keeps the pieces that the upload left alone.
  Where no piece of the place stands any more, the text beside it loses the mark too, unless it is the quote: the comment would else move to its far words, and an accept would replace those alone.
  A suggestion to replace or to delete loses every mark where the first run of its marked words does not stand whole, for the same reason: the next settlement would make the rest its quote.
  It loses them too where one of its own words is now a part of a longer word, in any of its paragraphs.
  Where the text to mark again stands in several textblocks, or is not the live text, the upload leaves the mark off each textblock that cannot carry it, as a question's mark in a code block.
  An upload that makes such a block of the live text of one textblock is refused, also where text beside the place has the mark.
  For an inserted suggestion it never looks for the quote.
  In each paragraph that it changes, it looks for all the text from the first marked piece to the last, and where that text has no certain place, the pieces lose their mark: a mark on words of somebody else would let a reject remove them.

- Request-time diagnostic writes and access lines never wait for the log pipe.
  Their bounded queues keep separate accounting, so diagnostic loss cannot appear as a lost access line.
  The default logger's queue carries the ERROR lines of 500s, those of recovered panics among them.
  After a full queue dropped writes, the next line that its writer starts is a WARN with the number dropped, and one queued line goes between two such WARNs, so a stream of drops cannot hold the queued lines back.
  That WARN takes no place in the queue and has no outcome in the queue's counter.
  A client built while the configuration loads keeps the default logger of that moment, so the first default logger already writes through the switch that later leads to the queue.
  A job that holds a lease writes its diagnostics to the diagnostic queue too, so a held log pipe cannot retain the lease.
  A full queue drops each write by itself, and a stop moves later writes to another queue, so log lines of which one vouches for the others go to the queue in one write.
  The bound covers queued payload and retained line-buffer capacities, including recycled buffers, so a burst of large lines cannot leave an unbounded allocation behind.
  The application drain keeps the metrics endpoint available through access-line abandonment accounting, without waiting for a scraper or promising that a final scrape is collected.
  At stop entry, captured default loggers switch to a separate bounded reporter, whose pipe writes are joined after that accounting within the exit budget.
  The switch comes before the end of the server's jobs, so their context is no child of the signal's: a signal that ended them directly would send their last lines to the queue that a held log pipe filled.
  GitHub receipt records stay on one diagnostic queue to preserve their sequence, and its close record precedes that queue's drain.

- Each module's dependency fields, server state and test fixtures live in files its component note claims, so changes of different modules edit different files.
  The shared assembly (`NewDeps`, `register` and `buildTestServer`) calls each module's part at its place in one sequence, which fixes the order of initialization and log lines.
  A field that several modules read stays in the shared struct.

- `internal/dispatch/api/core` holds the server state, shared request handling and both route registries.
  Code of one subject that other subjects call too stands in a package of its own, so that an edit of it compiles that package and its users, and not all of core and every subject.
  Where a subject lower in the order calls it, that package stands beside core: `core/documentkit`, `core/conversationkit`, `core/legionkit` and `core/checkkit`.
  Otherwise it stands below its subject: `search/searchkit`, `graph/graphkit` and `issues/issuekit`.
  `core/wirekit` holds how a request is read, how an answer or a refusal is written, and the keys that make a repeated write safe; it needs no `Server`.
  `core/sightkit` holds who the caller is and what it may see; it needs no `Server`.
  `core/goingkit` holds what the command bar may change, and how its question runs; it needs no `Server`.
  `core/requestkit` holds the steps around every handler that no other code of core calls, such as the keys that make a repeated write safe.
  Each package declares a `Server` that embeds the one of core, and a caller that holds only the one of core calls a method as `searchkit.Of(s.Server).RunKeywordSearch(...)`.
  Such a package imports only what stands before it in `checks/subject-order/depguard.yml`.
  Above it, each subject has a package under `api` for its handlers and route declarations.
  `issues/lists` holds the routes that list issues, above `issues`.
  `issues/plans` holds the routes of an issue's role holders and parent approvals, beside `issues`: neither imports the other.
  `issues/nodes` holds most of the routes of an issue's nodes, references and decisions, beside `issues`: neither imports the other.
  `issues/results` holds the routes that record and read the results of an issue's checks, above `issues`.
  Some routes that join several subjects stand in `usecases` or in `api` itself.
  From the lowest to the highest the packages are `platform`, `access`, `github`, `search`, `graph`, `inbox`, `issues`, `asks`, `conversations`, `documents`, `legion`, `checks`, `delivery`, `going` and `usecases`.
  None of them imports one that stands after it, or `api` itself, which assembles the server; `checks/subject-order` refuses such an import.
  `api/allroutes` imports each package that registers routes.
  The `api` and `app` packages import it before they mount routes or render the route index and OpenAPI documents.

- API tests compile in subject packages under `internal/dispatch/api/tests`.
  Editing a subject's tests rebuilds only that subject's test program.
  Only test targets can link the shared helpers in `api/apitest` and in the packages below it.
  Tests reach private API operations through subject bridge files compiled only with `testhooks`, the tag the module's Bazel test transition already supplies.

- The side-by-side run (`cmd/dispatch-side-by-side`) sends the same requests to the servers of two checkouts and compares what each answers, publishes and stores.
  It builds the route tests' program (`api/tests/routes`) at both checkouts: the base's records the requests, and each side's serves them on its own clone of one seed, so the server holds no code for the run.
  `internal/dispatch/sidebyside` holds what the command and the two programs exchange, and `sidebyside/comparison` the rules that let two unequal values pass, such as a generated id.
  `sidebyside/generate` makes further requests out of what a route declares, and only the route tests link it.
  Each rule has a name and a reason, and the report names each place where one was used, so a reader sees what a run without a difference does not show.
  A difference that a change makes on purpose stands in the run's `--subject` file with a reference to who accepted it, and in no rule.

- A transaction's writes wait in the platform's queue (`internal/dispatch/platform/writequeue`) until its commit, so the transaction reads before it writes and holds its written rows for the shortest time.
  The queue knows no subject.
  A subject that holds state beside the transaction ties it to the commit through the queue's hooks: documents lock their rooms before the commit and update and release them after it.
  The document ledger keeps the pending anchor of each comment with its write policy and event builder, and that of an ask until the ask is opened; `asks.Unsent` keeps the anchor of every other ask that the transaction changes.
  A refresh reads both, so it finds an anchor whose row no table holds yet.
  An event of an ask goes in before the facts that it caused, then comes the index of the ask's blocks and links, and last the event's number on those links (`asks.Event.Append`): a trigger on a fact can mark the ask for a new index, and only an index takes that mark away.
  A private API edit and its events are published only after a successful commit, by the caller of `Commit` and not by the queue.
  A commit that is proven to have stored nothing releases that private edit without failing the shared room or consuming another editor's pending update and author credit; an unknown outcome fails and reloads the room.
  Settlement can expose a repair before its commit, so a repair not stored still requires failure and reload even when COMMIT was unsent.
  The signals that tell every process's document rooms of the change leave from the documents' hook as soon as that commit has returned.
  A transaction that no document hook knows hands its signals to its writer, which publishes them once the commit has returned.
  A failed or rolled-back commit publishes no room signal.

- A writer of events hands them to the broker once, all of them in one call, as soon as its transaction has committed (`Publish` or `Committed`), because the broker takes that moment as their commit time.
  A writer with work to do between the two, or with several calls to make, reads `CommitReturned` right after the commit and passes that one time to each `PublishAt`; a write through the documents' ledger has it as `Ledger.CommittedAt`.
  A later time makes their live deliveries look faster than they were, or leaves them untimed (`events.LiveDelivery`).
  Each process sends its events' commit times to every process on one Postgres channel until it is told to stop: a send that the database does not answer gives its connection back late, which the shutdown would read as an answer.
  It makes one last send once its requests have drained, before its pools close and by the exit deadline, since a drain still commits events.
  A start that fails through `exitBoot` makes it too, before the process exits.

- A schema-dependent document write step returns all of its decisions before it changes shared state.
  `docs.UnderWriteSchema` checks the schema after the step and runs the whole step again as often as an install overtakes it, discarding each overtaken result and its staged effects.
  The runs end, because each further run needs another install that changes the schema; once the caller's context has ended, an overtaken run answers the context's error in place of another run.
  So an install fails no request by itself, and no install waits for one.
  A repeat that finds the room past the write's read point rebuilds its copy of the document from the stored history, the room's updates that the write stored ahead of its own, and its own updates, so a browser's edit between two operations of a write refuses nothing.
  A version that an install overtakes reads its document again, because a tree that was read under one schema holds that schema's defaults as values of its own, and a text made from it under another would hold the defaults of two.
  So each version's text, its token and the schema version it declares are of one tree, read or edited under one schema.
  A token goes with the tree it was made of: a version stores its edit's token only where the document reads back as the edit's tree, and whatever replaces that tree drops the token.
  The version names that schema by its digest, which is the same in every process that serves it, and a text read serves a stored version that names the served schema without a build of the room's document.
  A version that leaves out something of the room's document, such as what an old ask holds of its answer, names its schema too, and no text read serves it.
  A version that names another schema, or none because an earlier release or a copy stored it, can spell the room's document otherwise, so the read compares the two and serves the version only where they agree, or where the served schema cannot read the room's document.
  The issue-create duplicate gate and the seed run under one block schema: an install between them rolls the create back, and the gate and the create then run again from the start, as often as an install overtakes them.
  The gate reads on a connection and a snapshot of its own each time, because a gate that ends at its time limit closes the connection it reads on.
  The rollback comes before the next gate, so a create never holds two pool connections.
  A create goes past a refusal only with `force`, or where the refusal's record could not be confirmed.
  A create that went past one for want of its record also goes past a refusal of a later gate, and nothing records that one.

- A direct write that splits or judges block-schema content owns its schema check at the transaction boundary (`docs.UnderTransactionSchema`, `FenceTransactionSchema`).
  Its callback stages the whole decision, including refusals, and releases an uncommitted attempt before it runs again under the installed schema, as often as an install overtakes it.
  The check runs after every other step of the transaction, with only the database's COMMIT left to send, because a step that runs a statement gives an install time to land.
  A commit that may have stored its transaction is final, even if its response is lost.
  A refusal of the write's credential is final too, also where an install overtook its run: it has already dropped the answer that the write's idempotency key would keep, so another run could store a write whose resend finds no answer (`WriteCredentialRefusal.EndsWrite`, `docs.EndWrite`).
  An attempt that returns the Legion fence's refusal is final too, so a write that a raise overtook answers `STALE_EPOCH` once.
  A callback can run several times, so it sets again each value that it leaves outside itself.
  The callback holds every refusal and every read that block content decides: the checks of a close, the blocks of a selected plan, and the approval that the source of a taken task needs.
  Such a judgment runs once for each run of the callback, so nothing but the callback repeats it.
  No block schema changes what GitHub answers, so the repeats of a close and of a plan selection share its answers.
  A state write keeps a set of answers for each issue that it closes, and asks again where a read of that issue went stale.
  Each other question of a request to GitHub keeps its first answer within one round of `core.ResolveThenLock`, an error included (`core.FirstAnswer`); a merge gate round reads GitHub again when it repeats.
  Background item and document indexes use the same transaction fence for one attempt alone: an overtaken attempt writes nothing, leaves the work owed for the next tick and counts no failure.
  Edit notices and issue task counts compare the schema directly before their commits: an overtaken notice stays due for the next sweep, and an overtaken batch of counts is counted again in its pass.
  A check-state round writes CI expiry, whole-read requests and supersession marks outside its publication fence, each in a lease-fenced transaction of its own.
  CI expiry and whole-read requests record what the CI record holds, and a head write locks the row before the issue's owner.
  Each supersession mark checks its schema directly before committing without making the round final, so an install after that mark still repeats the round before publication.
  `internal/dispatch/store/storetest/outside_fence.txt` lists the functions that commit outside the fence of a callback; a test fails when it sees one that is missing there.
  The refs package receives the owner's transaction opener, and the outbox receives the API's boundary for its holder transaction that queues an undelivered comment, so neither depends on a document-service package or can move the check ahead of its commit.
  Decision migration work snapshots and zero-work counts name the effective schema; an install invalidates them even if no document edit was needed.

- A release moves the block schema without closing a document connection of the release that still runs: its migration leaves alone each number that a running release serves and runs without announcing the change (`store/quiet_types.go`), and each build holds back by its own manifest what it may not create yet (`pmdoc.Install`).
  The rule and its reason stand in [`processes.md`](../../docs/site/src/content/docs/dispatch/server/processes.md), under "Stored documents: the block schema".

- The room is the only writer of its rendering; a resident read keeps a rebuilt rendering in its own cache entry and never writes it back into the room.
  A settlement goes on past an install that lands before its version, because one that stopped would leave a question without its author, and the next pass credits whoever edited last.
  A settlement whose version an install overtakes reads the room and its authors again and runs the version stage again, so it keeps the repairs it has already made to its room and their events, which another pass would not recreate.
  Where an install lands before repairs that the item limit refuses, it stores the stamp and the author it chose for each question, leaves the anchors to the pass that follows, and schedules that pass without counting a failure.
  So an install wins over the item limit for the repairs, which the next pass plans again; block ids that do not fit put the document off, whatever the schema, with its anchors placed in the document as stored.
  It stores them in the transaction it already has: it never waits again for the owner lock while it keeps its room from closing, because the close of a deleted document holds that lock while it waits for the room.
  A count of the document's items holds for one block schema, because a write also stores the defaults that the served schema fills in; an install after the count makes the server count again before the write, and only a later edit uses up one of its few counts.

- An edit is stored only where the document's Markdown reads back as the document, or differs from it only in blocks that read back otherwise before the edit.
  The comparison leaves a heading's id out where it judges a block: a page sets it from the heading's words when a person opens the document, and Markdown has no place for it.
  Where the stored text reads back as another number of blocks, the id counts in which block is paired with which, so that no heading is paired with the same words in front matter.
  A part that holds nothing but empty paragraphs is judged as one empty paragraph, because that is what its Markdown reads back as.
  The read that proves it also counts what the text makes, so a text that reads back is not parsed a second time for its size.
  The layout of a rendering remembers that its whole text read back and what the text makes (`pmdoc.TextReading`), and the next edit of the same room then reads only the blocks it changes, each with the next block that is written on both sides.
  That decides for the whole text because what the parser knows at the start of a top-level block comes from that block alone, and every block outside the read keeps its text to the byte.
  Of a table that an edit changes, the header and the changed rows are read, and of a typed block the first, the changed and the last children.
  Footnotes reach past their blocks, so a block that refers to one is read beside a short definition of each label that it names and the document defines elsewhere, and an edit that changes the labels reads the whole text.
  A first rule that a reader would take for front matter reaches past its block too: an edit of a document with one reads the whole text, as does one after an install of another block schema and one whose changed blocks read back otherwise, which gives a refusal the words it always had.
  The version that an edit or an upload writes stores that reading beside it (`document_version_totals`), and the next edit of a document that no room holds starts from it where the text, the block schema and `pmdoc.RendererVersion` are the same.
  Two documents can have one text that only one of them reads back as, so a stored reading holds for the document at one update of its history and for no later one.
  Where another write lands between the edit's load and its lock, the edit reads the blocks that this write changed in the same way, and goes on from there.
  Only a comment's own write moves it along: one that sets or takes a comment's mark, or that only records a comment's change beside the text.
  A settlement that its timer or the last page to close starts ends with the document's reading in place: where none stands at the document's last update, as after a person's typing, an accepted suggestion or a reworded question, it reads the text back once after its commit, with no lock held, and its reading stays out where a newer one stands.
  One that a request, a page's first edit or a shutdown waits for stores no reading, so where none stands the next edit of that document reads the whole text.
  A document that holds a block which reads back otherwise has nothing to remember, so each of its edits reads the whole text and logs that block.

- An operation that writes blocks, an `insert` or a `replace` whose text is blocks, is also judged on its own, against the document before it, so that a refusal names the operation.
  That check reads the blocks changed since the last tree of the batch that is known to read back (`pmdoc.ReadBacksOf`), each with the next block that is written on both sides.
  An edit keeps what it has read until that is longer than the document, so the check of the whole edit, or an operation that brings a text back, does not read it again.
  Both read the whole text where those blocks read back otherwise, where all that the edit has changed so far holds half of the document or more, and where the marker of a list that the edit left alone turns with the list before it.
  Once a whole text does not read back as its document, the rest of the edit reads whole texts alone.
  Most edits then read less than one whose operations each read the whole document.
  One whose checks need the whole text all the same reads those blocks beside it.
  The answers are in every case those of an edit whose operations each read the whole document.
  An operation that refers to a footnote which a later operation of its batch defines is judged at the end of the batch instead, against the document that the batch started from.
  The move of a list item has no check of its own: only the spacing of the lists that it changes is settled, from the same blocks.
  Every spacing that an operation settles comes from the whole text in a document with a paragraph that has children and nothing in the text, as one of line breaks alone: the comparison of the whole document then finds its blocks by a search.

- No code writes into a Dispatch document tree that another holder can read: what an operation of an edit batch makes can share each block that the operation left with the tree before it (`internal/dispatch/pmdoc/path_copy.go`).
  `pmdoc.ValidDocument.Edited`, `pmdoc.BlockTexts` and `pmdoc.MarkSplits` know a block they have read by its node, so a write into that node would also make their answers stale.
  A function that writes in place, such as `pmdoc.EnsureBlockIDs`, is given a tree of the caller's own: a fresh parse, or a `Clone`.
  The last steps of a `replace` by blocks (`settleBlockReplacement` in `docs/edits.go`) alone are given a tree that shares blocks with the one before it.
  They write only into blocks that the replacement made anew, and into copies of the blocks that hold an id which they look up, since a document can hold an id twice.

- `internal/dispatch/asks` alone writes an ask, but for its access column, `project_key`, and hands every other package what it reads of one.
  A write takes the proof that its caller holds the lock of the ask's owner (`store.OwnerLock`), and refuses the ask of any other owner, so no write forgets the lock.
  Only the seed of a test database and tests write one beside it, through `askstest.SettleAtOnce`, which takes no such proof.
  The row security triggers and the key fill write that column, as they write the access columns of a search item (the item on the search word counts, below).
  A write leaves its result with the transaction (`asks.Unsent`), and the next write of the same ask starts from it and not from the table.
  Who follows an ask, and whom it waits on, are read from the tables.
  Who left it is read from the graph, from the newest `followed_by` link of the ask and the session (`recipients.Leaves`).
  Writing in the ask's thread again ends the leave.
  It hands its caller the event to append, and a commit that misses one of those events fails, so no ask changes without an open page hearing of it, but for the two changes below.
  `asks.RespellAnchor` hands out none: it writes the id of the document in its canonical spelling, and the ask quotes the same text of the same document as before.
  `asks.RefreshAnchors` hands out none for a refresh that changes only the record of an ask's torn words, which no page shows, or that only says of an answered ask that its text is gone.
  Asks know no document: `docs` calls them for the asks a document holds, and what touches an ask and a document at once is a use case.
  `docs` decides what a new version leaves of an ask's anchor; `asks` writes the row and hands out the event.

- Others read an ask through `internal/dispatch/asks`, and no other subject names its tables but the graph, the store and the reads at a past time, which copy none of its rules.
  A read that names no issue, document or ask leaves out what its reader may not see, by one rule (`access.OwnedRowClause`); the caller of one that names them has judged them before.
  The list of what a person said to asks (`asks.Reads.SaidBy` and `asks.Reads.SaidAndMarked`) holds an item to two rules, so that it is never wider than either: `access.ProjectClause` on the project of the item's `person_answers` row, and `access.ItemClause` on its ask, which reads the table of asks for each row that is counted.
  The marks that a person put on answers (`asks.Reads.Agreements`, and those that `asks.Reads.SaidAndMarked` reads with its page) are held to two rules of the mark's ask in the same way: its sight (`rows.Sight`) and `access.ItemClause`.
  The functions that end in `Unchecked` and the select `Judged` hold no such rule.
  `Locked`, `OfBlocks` and `OpenRequest` read for a write: they take the lock of the ask's owner, judge nobody, and need no such name.
  An ask of this package (`asks.Ask`) has no JSON names and refuses to be encoded or decoded, since it would lose fields there without an error.
  `Ask.Wire` makes the form that answers and stored events carry, `model.Ask`, and the compiler refuses it when the two types differ.
  A list that joins several subjects puts a finished select of `asks/rows` in its statement, by the names of the columns that it needs, and pays for no lookup that it does not name.
  `asks/followrows` holds the select of the followers' rows alone and imports nothing, because the append of an event reads them too (`internal/dispatch/recipients`) and `asks/rows` stands above `events`.
  Two places keep a rule of their own.
  The answers of a session (`internal/dispatch/sessionanswers`) show an ask on a file of an agent's conversation to everyone who gets the session's list, except to a reader for whom the answers of that agent are closed, as the text of their route says.
  The delivery audit (`internal/dispatch/deliveryaudit/trace.sql` and `comments.sql`) names the table `asks`, because people also run it with `psql`, and a test holds the state that `trace.sql` shows of an ask to the one that `asks/rows` reads.
  Whether an ask is open is asked in three ways, by its row, by its node or by both, and each list keeps its own: one test for all would change answers while two builds run.
  The test by its row stands in `model` (`AskRowOpenOf`), below `asks`, because the graph and the reads at a past time ask it too.

- Who follows the thread of a comment, and who left it, is read from the `followed_by` links of the thread's first comment alone (`recipients.ThreadFollows`).
  The newest link to a session decides: it is asserted where the session follows, and not where it left.
  A comment that the session writes in the thread after it left ends that leave: the session gets replies again, and its newest link still says that it left.
  A session that only wrote in the thread has no link.
  A follow and a leave each append the event `thread.follower_added` or `thread.follower_removed`, and then write that link with the event as its cause (`internal/dispatch/api/conversations/thread_followers.go`).
  They write no row of `comment_thread_follows`, and no command and no answer reads that table.
  An earlier release that runs beside this one writes the table alone, so the trigger `comment_thread_follows_link` gives each row that is written there its link before the commit.
  It takes the actor from the same event, and a row without that event fails.
  A link to a follower does not change the revision of a comment, and changes that of an ask.

- An answer that lists who follows a question or a comment's thread leaves out each session that its reader may not see, by the rule of the agents' titles (`core.Server.SessionHidden`).
  Delivery reads the followers without that rule, so a reply reaches a follower that its writer does not see in the list.
  The answer to a follow names the session of that follow to whoever gave the command, without the title of one that they may not see.

- `RepairIssueAsksOf` (`internal/dispatch/api/issues/issuekit/issue_ask_repair.go`), which puts right the asks of an issue that closed or reopened, stands in `api/issues/issuekit`, since `api/issues` and `api/usecases` both call it, although what touches an ask and a document at once is a use case elsewhere.
  It reads asks through `internal/dispatch/asks` and `asks/rows`, writes them through `internal/dispatch/usecases/asking` under the lock of their owner, and reads the issue, its events and its documents by their tables.

- `internal/dispatch/agreements` alone writes the table `agreements`, which holds what each person agreed with: an answer to an ask, or a decision.
  A person has one row for an answer, and for a decision one for each text of it that they agreed with.
  So another person's agreement takes none away, and neither does a change of the text.
  A row names the token or the session of the agent that agreed for the person.
  The person's own agreement takes the place of one that an agent made, and never the other way round; the person takes back both, and an agent only what an agent made.
  Each other package reads the table through what this one gives it (`OnAnswers`, `OnDecisions`, `Standing`), and a decision shows the newest agreement with its present words, or the newest of all where none has them (`Kept`).

- For a build that does not know `agreements`, the database keeps what such a build reads and writes: the view `answer_agreements`, and for decisions the table `decision_keeps`, the link `kept_by` and the value `kept_text_sum` of the graph.
  Three deferred triggers, over two functions, carry each agreement with a decision over at the commit, in both directions.
  No program of this release reads or writes these places, so they can go once production cannot return to such a build (`internal/dispatch/store/README.md`, "Rolling releases").

- What Dispatch answers about one agent (`/agents/{session_id}`, in `internal/dispatch/api`) to a reader who may not see it is what it answers about an agent that it does not know, so that no answer tells the two apart.
  While no project is private, these routes run for each full member the statements that know nothing of this rule.
  A limited member is held to it then too.
  An agent's messages and files ask whether the reader may read the agent's conversation (`access.SessionClause` with `access.SessionContentClause`, which `access.PartyClause` holds for a file), and the message list also asks for each message (`access.MessageClause`).
  An agent reads what it wrote itself, also to an agent whose answers it may not read, so each list, count and mark of a person's conversations with agents asks for the answers of the agent that is addressed (`access.ConversationClause`) and not for the first message.
  Each reply in it then follows the rule for messages (`inboxsql.ReplyRead`), with two exceptions.
  A new reply ends a dismissal for the person whether they may read it or not, because a trigger does that (`user_agent_thread_dismissed_clear`).
  An answer that the daemon writes in the name of the addressed agent is in the lists, and `GET /messages/{id}` holds it back while a project is private, because it goes by the session of the daemon's credential.
  A message to an agent that its sender may not see, or that nobody knows, is stored and tried as every other, but the answer and each later read show its attempt as it was at the commit (`access.AttemptClause`) and name no recipient, because the result of the attempt can hold the agent's title.
  A stop for such an agent is not sent.
  The answer kept for a stop's idempotency key goes back only to a caller who still sees the agent.
  Another agent can answer or report a failure in the place of the one that was asked.
  A reader who may not see that other agent gets `the delivery failed` for its words, in the attempt, in its event and in the kept answer of one more attempt, and a null `reply_id` in the attempt and that kept answer.
  On an issue the reason goes by the agent that was asked alone, since what another agent says there goes by the issue.
  The answers of a session are the exception: they close for a session that `session_projects`, `session_reached_projects` or a credential that it used (`agent_sessions`) places in a private project hidden from the reader, and never for the session itself.
  A personal token proves a person and not a session, so a stricter rule would take its own answers from an agent that works with one.
  The same rule leaves a post on a file of such a session's conversation out of the answers of another session that the post was delivered to.
  Where the request's person may not name the session because it is a Legion daemon's, the refusal comes before that rule: the session's name holds a project's key, so every such name gets one refusal (`core.NamesDaemonSession`).
  The unsubscribe requests of a session close by that rule too, to each caller whose credential proves no session, but not for a session that now acts for the caller's own person: its program has to end what it follows in a project that this person no longer sees.
  For the same callers the list of any other session leaves out a request about an issue or a document of a project that is hidden from them.
  Each direct message in the answers goes by its parties (`access.DirectMessageClause`), as in the conversation itself.
  While a project is private, the answers of a session of which Dispatch has no record close as well, to every caller but the session itself and a personal token (`sessionanswers.Unfound`).

- Of somebody else's agent, a limited member sees its id, its kind and whom it works for, and no more, while every project is public too (`access.SessionClause`, `access.HiddenSessionClause`).
  So the answers of that agent close to them.
  The settings for new issues name such an agent to them where a login of it names a project of theirs (`access.AddressedSessionClause`).
  To such an agent they may write too, and they read the threads that they or an agent on a credential of theirs wrote in, answers included.
  In the conversation with their own agent, they also read what another agent wrote that they may write to.
  In both, a message that stands in a project that they do not see stays closed to them (`access.DirectProjectClause`).
  What the listener says of an agent (its title, folder, machine and roles, and whether it runs) reaches a limited member only for an agent that they signed in to, since a token that Dispatch made only names its agent (`ListenerVisibleSessions`, `internal/dispatch/api/core/visible_sessions.go`).
  An agent that only such a token named stays theirs on the items that it wrote, and reads as one that does not run.
  The claim that it holds reads as the claim of any session that they may not see: it stays while the agent runs, so another agent of theirs does not take its work.

- `internal/dispatch/github` alone writes and reads a person's linked GitHub account and its pending links, what GitHub answered of a repository and of who may read it, and the cache of source lines.
  Every other package calls its functions.
  A read there that judges no reader is named `…ForNobody`, and its caller shows what it read to no one before the reader's own check.

- `internal/dispatch/asks/routes` answers the requests for asks.
  It holds no SQL and no handle on the database: it calls `asks` and the use cases, and takes from the web server, through one interface (`Kit`), what a request and its caller are, and whether that caller may read the ask that a write names.
  `api`'s table of routes still names each of these routes, who may call it and what it answers, so the tests that walk that table hold them too.

- `dispatch ask` has a new question compared with earlier answers before the question exists (`internal/dispatch/asks/compare`), because a person must not get a repeat first and see it withdrawn later.
  The comparison is a dry run of the create: the same route with `dry_run=true`, which answers the verdict and opens nothing.
  The model needs seconds, so the request stays open for up to 15 and holds no database connection meanwhile, and it ends with its caller or with the server.
  Its time is measured apart from the creates, since it is the model's and not the route's.
  The command refuses a likely repeat, and the create does not: a create that refused a late result would stop a question after the command had given up waiting.
  So nothing that a create says of its comparison makes it fail, and a program that calls the API without a comparison creates questions as before.
  The create fixes the outcome in its own transaction, and a verdict that comes after it changes nothing.
  Only an answer that the person gave themselves refuses a question: an agent's record of what a person meant would else stop the very question that could correct it.
  The package finds nothing and judges nothing itself, because a subject imports neither the search nor `internal/dispatch/reviewer`.
  `api/core/conversationkit` gives it the model, and the server gives it the search when it starts, since `api/core` stands below `api/search`.
  It keeps one row for each question that the command sends in `near_copy_checks`, beside the checks of new issues, so that one query counts both checks by one set of words.
  A refused question stands nowhere else, so a refusal whose row cannot be written is none.
  `docs/site/src/content/docs/dispatch/server/ask-comparison.md` says how an operator runs it and counts its refusals.

- The comparison reads the answered questions of the project and of the parent issue exactly, and never walks the graph that all projects share: there, a question that the agent may not read can change which readable ones it finds.
  Its time therefore grows with the project's answered questions.
  One such read runs at a time in a server process, since several slow the creates beside them, and a comparison whose read gets no turn soon is not made.

- `internal/dispatch/reviewer` holds each call that asks a model about one record: Rewrite, Define, and the comparison's `Settle`.
  `Settle` sends exactly the request whose error rates were measured, with no effort, no thinking and no cache mark, and it asks for one reply.
  Its model group is its own, so that a change of Rewrite's model changes no refusal.
  A change of its prompt, of its cuts, of what `internal/dispatch/credentialtext` replaces or of the number of earlier questions needs a new measurement.

- A change that no single subject can make is a use case (`internal/dispatch/usecases`).
  It opens the transaction and takes the owner's lock, or runs under its caller's where the change is a part of a larger one, as the asks of a closing issue are.
  It calls each subject and returns the events to publish, with the time when its own commit returned; it names no table and imports no database driver.
  The web server gives it what only a request knows: what the caller may see, and the rules of subjects that have no package yet.

- An issue's close or reopen, heard on the room bus or found by the stored-state reread, makes each document process read current state; the message carries no transition identity.
  A process revokes sockets whose admission used the other issue state even when another admission already refreshed the room's record, but a repeated notification leaves correctly admitted sockets and settlement credit intact.
  The process then closes the document's room and arms the settlement that the document owes again, so a close ends no settlement: the documents that a close only marks have nothing else that settles them soon.
  Admission holds the record before its issue read, and read-start ordering prevents an older result from replacing a newer one.
  A room load reuses an admission's issue read only when the socket that starts the load still holds that same record; other loads read the issue themselves.
  A server write goes by the issue's row, which it reads under the owner's lock, and never by the record: until the process hears of a reopen, its record still says closed.

- A change that needs a settlement leaves a row in `doc_settlements_pending` in its own transaction.
  A change of which blocks a document shows leaves such a row, or a block index (`document_blocks`, `document_block_versions`) that is up to date, has no record of the latest version (`document_indexed_versions`), or is empty beside a latest version with text.
  One exception leaves nothing: an update that waited for another one and is stored after it.

- A settlement is due 2 s after the last edit, and at most 60 s after the first edit that no version holds (`latestSettle` in `docs`).
  Each edit starts the 2 s again, so without the 60 s a document that somebody types in without a pause would get no version.
  A settlement that is due by the 60 s stores a version of the text that it read, also when edits come while it runs, and those edits wait for the next one.
  The time of the first edit is kept in the memory of the process, because some writes set `doc_settlements_pending.marked_at` to the present time.

- In one process, the settlements that timers start run one at a time for each issue (`settleLines`).
  A close or an answer can arm hundreds of them at once, and one that waits in the line opens no document and takes none of the four places that the next point describes.
  Another write to the issue gets the lock between two settlements.
  A settlement learns its issue from one short read, and these reads run one at a time in the process too.
  Where that read fails or takes too long, the document is armed again, because a settlement outside its issue's line could take a place from the other issues.
  Settlements that no timer starts run outside the line: those of a close that settles what is owed first, the one before an accept or a reject of a suggestion, the one before a page's first edit, the one after the last browser leaves a document, and those of a shutdown.
  A shutdown does not open a document that still waits in the line: it refuses the write into the room that most of them need, so opening them would only use up the time of the other documents, and the next process settles them.

- At most four settlements run at one time in a process (`settleLines.places`), whether a timer, the last browser, a close, an accept or a shutdown starts them.
  Each opens its document and renders all of it, so hundreds at once would take the memory and the connections of the process.
  The settlement before a page's first edit takes a free place, and runs beside the four where none is free.
  The person's typing waits for it, and it decides where a comment belongs from the text before that edit, so it can neither wait for other documents nor be left out.
  A settlement takes its place when it has its issue's lock, so settlements that wait for busy issues take no place from the documents of free ones.
  Where no place is free then, it gives the lock back and waits for a place without one, so it holds up no write.
  With a place in hand it waits at most 1 s for the lock before it gives the place to another settlement and begins again.
  After each stop at its time limit that wait is twice as long, up to 5 s.
  A document that is not open is the exception: its settlement takes the place first, because the load needs the memory that the places bound.
  It waits for its issue's lock as a step of `store.Pool.InBackground`: in memory, without a connection, and behind the writes that wait, for a few seconds.
  A settlement that a request or a stop waits for lets no write go first.
  A close waits at most 3 s in all for the places and the locks of its settlements, the lock of the document itself included, and the same holds for an accept or a reject.
  The work of a settlement that has started does not count, so a close of a large document takes longer.
  The 3 s belong to the request (`WithOneSettlementWait` in `docs`, set in `api/write_attempts.go`): a close that begins again, because its checks changed or because it met another write, has no new ones, and a status change of several issues shares them among all its issues.
  What is still owed then is armed again and settles later.

- A settlement that gets nowhere stops and runs again, so that it cannot keep its issue's lock (its times are in `docs/settlement_limit.go`, and what a stop stores in `docs/settlement_stops.go`).
  Until its first change of the open document or its last write, it has 60 s, which grow with the document, and 5 s from the time it got the lock.
  The time that it waits for a place does not count, because the other settlements decide how long that is.
  A stop there changes nothing, so the document stays open and the stop counts as no failure.
  The row in `doc_settlements_pending` holds the number of stops and the time of the next try, a minute later, so that each process gives that try twice the time, and edits neither bring it forward nor hold it off.
  After its first change it has 30 s, and its last write has a limit of its own, which grows with the document.
  Only a database that does not answer reaches these two, and the document then closes and loads again, because the open document holds a change that is not stored.
  A load of the document goes on when its settlement is stopped, because a browser or a request can wait for the same load.
  The settlement before an accept, before the close of an issue, before a page's first edit and in a shutdown does not wait for the next try.

- A process that stops keeps no browser and no issue for a settlement that is stuck.
  It lets the browsers of a document go as soon as their edits are stored, and ends each settlement that still runs when the time of the stop's own settlements is over (`ShutdownDrainBudget` in `docs`), one that a request waits for included.
  That time begins before the stop takes the lock of any room, because a commit that the database does not answer keeps its room's lock.
  So another process gets the document's lock, and the row in `doc_settlements_pending` tells it what is still owed.

- Before an accept or a reject of a suggestion opens its transaction, the API runs the settlement that the document owes (`Service.SettleDocument`).
  It does so before the step that a block schema install repeats, because a repeat keeps its place in the line of writers, and an edit that the settlement waits for would stand behind that place.
  The text that the decision takes out then stands in a version by those who typed it, with its event and its approval, as if the person had decided after the document's timer.
  A version written inside the decision's transaction could not do this: a transaction carries one document's approval at most once.
  It tries once, because each attempt while somebody types can save one more version.
  Where it fails, the log says so and the decision goes on, so an edit that no settlement can store blocks no decision.
  An edit stored between this settlement and the decision stands in no version of its own.

- A close, a reopen and the ask repair find the documents to open by those rows and that index, so a writer that leaves neither hides its document from them.
  Of the documents that only copy a question that it withdraws, a close opens those that its transaction changed.
  It leaves each other copy a row, in one statement, and the settlement of the copy writes the state.
  The ask repair opens documents only where it withdraws or restores a question.
  Where a closed issue only owes settlements, it arms them, because to open those documents itself it would hold the issue's lock until it has written into the last of them.
  A document that cannot be read is indexed with no block, as one without text is, so the length of the latest version tells the two apart.
  An index whose version was only cleared, as `rebuild-refs` clears every one, still holds the blocks of the latest version, so they read it as up to date.
  Their query compares each document's blocks with the question ids as one hashed subquery (`in (select unnest(...)) is true`): PostgreSQL prepares the ids of an `= any(...)` again for each document, and without `is true` it can plan a join.
  The query asks about each document by itself, with a `limit 1`, because PostgreSQL answers a plain `exists` over the list of block ids by reading the block index of every document in Dispatch, while the issue's lock is held.

- A reopen reads the latest version only of the documents where it can move an approval.
  Those are the documents approved at an earlier version, those that an open or restored approval request names, and those that its own transaction has versioned or reviewed.
  One query finds them, because a reopen holds the lock of its issue tree, so a statement for each document would hold up every close and reopen in that tree.
  The query finds the open requests by their issue: the index of requests by document would read its pending list again for each document of the issue.

- Each document process judges its open sockets' pages against the live processes' block schemas again every live window (`docs.RunSchemaAdmission`), and closes a socket whose answer has changed in either direction, so that its page connects again and is judged anew.
  It leaves a socket that is read-only for another reason: its reconnect would get the same answer, and each later check would close it again.

- An open document sends every reader the same marks, and the same record beside each comment's mark, and some readers may not see the agent that wrote one.
  So a new mark or record names a person, and `unknown` for an agent (`docs.MarkAuthorOf`); the comment routes name the agent.
  A mark that an earlier build wrote keeps its agent's id.
  Such a record keeps it until Dispatch stores the record again: at an edit or a deletion in the thread, a change of the comment's state, or a reply.
  An answer to a mention's delivery stores no record, and neither does any write in a retired document.

- Two processes, of two builds while a release rolls, serve one database (`docs/site/src/content/docs/dispatch/server/processes.md`, "Two builds at once"), so state a later request needs lives in Postgres or a signed cookie.
  The trees and lists a process keeps in memory are caches, each held to a share of its memory limit (`internal/dispatch/memorybudget`) and rebuilt from Postgres, but for the answers its GitHub clients keep for their conditional reads (`githubapp.ConditionalReads`), which a restart rebuilds from GitHub, one full read of each URL.
  A GitHub 304 updates the stored answer's metadata and validator only when its own ETag selects that response under RFC 9111 §4.3.4 and that exact answer remains cached, so an unmatched or late validation cannot replace a newer answer or restore one the byte bound evicted.
  Each GitHub client also keeps the rate holds it learns, so a request that waited for its REST permit is not sent into a hold its client knows, and this check makes no database read.
  A hold whose write to Postgres failed lives only in that client until it ends, which is safe because it stops that client's own requests alone.
  Another process then learns of that limit only when GitHub refuses a request of its own.
  A kept comment list is built on only while the history of marked writes since it was read is unbroken: a restore, a truncation, a rewrite or a restarted database server gets every list built again, and no list is kept while a marking or guard trigger is not enabled for every session.
  At the present, the `ETag` of a comment list or of an issue's page of events is made for one reader or from the answer's bytes, because the document that a `#id` names can differ by reader, and a visibility change can write no event.
  The store's triggers move a comment list's watermark with every write that decides a listed document, so for a list at the present the validator reads no comment and a `304` to a reader who sees every row costs the same at any length.
  `GET /api/v2/issues/{key}/comment-threads` with `after` is the exception: it finds the issue's newest thread among all its comments before it compares the `ETag`, because an `after` above that thread is refused and never answered `304`.
  Where a process keeps the rows of a comment list for several readers, a build for another reader first reads again each kept row whose documents can differ by reader: without that read, the row would show one reader the documents of another.
  One exception is `ReceivingBodies` (`internal/dispatch/api/core/wirekit/request_key_received.go`), state a later request reads from one process's memory alone: the count of each keyed request body that process is reading, which `GET /api/v2/request-keys/{key}/received` answers to the caller the key belongs to.
  It is safe there because only the process reading a body can answer how much of it has arrived, no request needs that answer, and every other process answers 404, which tells a client nothing, so the client keeps the silence bound it had.
  A process also keeps its boot's keyword ranking in memory, so a process that started before its database held `pg_textsearch` ranks differently from one that started after.
  Each process reads the database's state again at boot, so a restart loses no state another request needs.
  An ask's inbound count is kept in Postgres across requests (`internal/dispatch/refs`'s kept counts): a read answers the stored count only where the database holds no mark of a write the count has not seen, under the storage identity and the build's definition it was counted with, and otherwise counts it live.
  Its marking triggers and the guards of its own tables fire in every session, and each process whose roles include `worker` runs the worker that counts the marked asks again.
  A logical-replication apply into a database a server serves fires no statement trigger, so it leaves its writes to ten of the twelve counted tables unmarked: after one, the operator runs `insert into public.backlink_pending (kind, key) values ('everything', '')`.

- At its start the server gives the Go runtime a memory limit of three quarters of its container's (`memorybudget.SetGoLimit`), and `GOMEMLIMIT` wins over it.
  Without it, the runtime does not know the container's limit, and lets the heap grow to twice what is live even past that.
  The shares of the caches and of the open documents follow the container's memory, or `GOMEMLIMIT` where it is set, and never this limit.

- Stored display trees and version-text shortcuts carry the effective schema's content digest, never a process-local serial.
  The key of a display tree is the text's sum qualified by that digest, so a process finds only the trees that its own schema made, also while two builds serve side by side.
  The background passes over a document compare the digest of its stored version too: a version that another schema made, or that names none (an empty digest), is read back where its text differs from the document's.
  An edit and the carry of an approval compare the texts alone.
  The rows that a process keeps of a comment list hold display trees, so they are kept under the block schema that was served before the list was read.

- A process's open documents are held to `DISPATCH_OPEN_DOCUMENTS_LIMIT` (`internal/dispatch/docs/roomlimit.go`).
  Without that setting, the limit is a third of the process's memory limit, or 1 GiB where it has none, because the Go heap grows to as much as twice what is live before a collection and the caches need room beside it.
  The runs that measured a third cover a server with 24 GiB that holds up to about 4 GiB beside its documents.
  A document that does not fit closes others that nothing uses, the one used longest ago first and one that an agent's edit keeps open too.
  A load, a write and the end of a page count as uses, and a read of the open document does not.
  Where nothing unused is left, a page waits for a close that is under way, because that close gives its space back.
  If it still does not fit while another document loads, its page waits for that load too, because a loaded document is charged much less than one that is about to load.
  It looks again when the first of them ends, and waits at most 45 seconds in all (`loadWait`).
  If there is no space then, its page's socket closes with 4503 `DOC_BUSY`: a document page connects again by itself, and an Inbox pane that has not drawn its document shows the question without it.
  Once the server stops, a page that waits gets its 503 at once and starts no load (`EndWaitsForSpace`), because the stop waits for it.

- An open document is charged before it loads, when only the size of its stored rows is known, because pages that connect together after a restart would all pass a check made later.
  Until it is loaded, its price is 512 KiB and 96 bytes for each stored byte, more than the heap of each history that the heap tests load (`chargeCoversOpenDocuments` in `room_limit_heap_test.go`).
  Once it is loaded, it is charged for what it holds (`openCharge`): what the ygo fork counts in the document (`crdt.Doc.HeldBytes`), what cuts can still add to it (`crdt.Doc.CutBytes`), and two bytes for each stored byte, for the kept rendering of its text.
  A history of 13.6 MB that is mostly deleted text takes about 13 bytes of heap for each stored byte, so the price before a load alone would hold a server to a few such documents.
  What its rendering keeps is charged as it changes (`roomRendering.chargeKept`): 192 bytes for each block, and the blocks of the last read until the next edit drops them.
  The same test holds the charge to the heap of the shapes that cost the most.
  An edit is charged what its update can add to any document (`crdt.UpdateHeldBytes`) and three bytes for each of its own, and the next fold counts the document again.
  A count after every edit would take milliseconds for a document of 40,000 pieces.
  A document is also charged 40 bytes for each client id that it refuses: the writers of a history that a rebuild replaced, and those of whom the page check refused a parked part.
  Those ids live as long as the open document and the room's instance only points weakly at them (`roomClients`): an idle database connection keeps the context of its last query, and through it the instance of a closed document.
  So a write empties what its context carries once it has ended: what stays there is in memory for as long as the connection is idle, and the limit does not count it.
  A page writes only under the document's text (`prosemirror`) and its marks (`marks`): a room applies nothing of a page's update that writes under another root, and answers it as not applied (`installPageUpdateCheck`).
  The part of an update that waits for a missing edit shows its root only once that edit arrives, and is refused then.
  A fold shortens the stored rows and leaves the open document as it is, with its items apart, so the charge after a fold counts the items that the open document has.
  A process's first document also sets up what the process holds once, less than 1 MiB, and no document is charged for that.
  An agent's write, a save, an edit and a page that joins an open document are never refused for that limit, since each would lose work or split a document's readers, so they can pass it.
  When one of those uses ends, the process checks the limit again and closes documents that nothing uses.
  Within the limit, a document that nothing uses stays open until its idle minute ends, or, where a save opened it, until that save ends, and for 30 minutes after an agent's edit.
  A document larger than the limit keeps its full price beside its capped charge, so the cap cannot hide that it must close once unused.

- A document stays open for 30 minutes after an agent's edit (`internal/dispatch/docs/room_idle.go`), and it is the open document itself and no copy, because a copy would have to repeat each rule by which an open one learns of another server's write.
  Where such a document fails while a page has it open, the open document that takes its place keeps the rest of the 30 minutes.
  A rebuild closes such a document first, because an open one keeps the history that the rebuild replaces: the server that owns the document closes its own when it is asked, and the server that rebuilds closes its own.
  No other server is asked, and each closes its document at the signal that follows the rebuild.
  A read or an edit on a server that the signal has not reached reads the stored head first, so neither shows the old text, and a page does the same but waits at most one second for it.
  A rebuild closes its own server's document last, after the first look at the owner and at the builds that serve, so those refusals close nothing there.
  A rebuild that is refused because the document loads, or at the second look at the owner and the builds, leaves the document closed, which costs one load and no text.
  That close gives way where another close of the document runs, because its caller holds the document's lock and the other close can wait for an append that waits for that lock.
  A document that a rebuild's own write was read from closes only while that write is alone in it; where another close took the document away, the rebuild is refused, because the write can hold text that was never stored.
  A rebuild is refused while a person's text of the last minute waits for its save, because it starts from the last saved version and would drop that text.
  A write at the item limit that rebuilds the document on its own server is not refused for it, because it starts from the text of the open document.
  A save that still waits for the lock of its document's owner does not hold the document open for a rebuild, because the rebuild can hold that lock.
  Once the save has the lock, it holds the document open, and it starts again where its document has closed meanwhile.
  A server closes a document for another server's question in a goroutine of its own, at most eight at a time, because the close can wait for a reader or a save and the questions about other documents wait behind it.
  A kept document leaves its stored updates unfolded when it closes, because others wait for that close: a stopping server closes all of them within one short limit, and the pass for unused documents, the limit and a rebuild go on once it ends.
  The server that opens the document next folds them.
  Dispatch and not ygo closes the documents that nothing uses, because ygo has one timeout for all of them.

- A source's question-map scope, revisions, body and copy sources share one read-only repeatable-read snapshot, so a concurrent edit cannot pair a new validator with an older answer.
  For `GET /api/v1/references/questions`, opening statements share the transaction's begin round trip, and copy-source reads share its commit round trip; without pending copies, the transaction commits separately.
  `GET /api/v2/asks?source=` reads its question map in a `store.Pool.Snapshot`, with a begin and a commit of its own.
  A direct document map without pending copies uses one statement and no explicit map transaction.
  Current caller grants are checked separately from revision equality, and the parsed-block cache holds no authorization result.
  That cache keeps the question blocks of the versions a process read last, 32 MiB of them at most (`questionBlocksCacheBytes`), and a version it dropped is read and parsed again.
  A block that was copied from a question that the reader does not see reads as a copy of no question, and a write of a state on it says so too (`refs.QuestionMapCopies`).
  The tag of a map that holds copies is honoured only for a reader of every row, since it does not say whether the project of a copied question turned private after it.

- Short-answer replay and reference-graph frames share the current-source access decision in `internal/dispatch/refs`.
  A saved answer can quote an uncited model input, so the run must still exist and every input, citation and source post must remain readable to the caller by project or conversation access before any saved frame is returned.
  The stream resolves access again before each saved frame; the graph selects source access and frame payload in one statement snapshot using the request's resolved viewer.
  A viewer that sees every row omits project and conversation predicates and needs no session or project source row; each issue, document, ask, comment and message source must still exist.

- The ask, ask-list, Inbox and comment-thread reads of the API send a fixed number of round trips, whatever number of asks, replies, edits, answers or backlinks they answer with.
  Each read sends its independent statements as one batch per stage, so a side read queues into its stage's batch and sends no statement of its own, but for one read after the stages.
  A read of one ask or one comment asks the document service, once, for the block that its anchor stands at (`docs.PositionOf`), which can read the database; no list does.
  A page that holds asks sends its reply-side stage even where no ask has a reply; only the read of one ask skips an empty one.
  The read of the listener's stored answer, which judges the asks' routes, is the last statement of that stage: where it alone fails, every other row is already read, so the read answers with the routes unknown although its transaction has ended.
  Where PostgreSQL does not prepare that statement, since it refuses it or the connection is lost, none of the stage has run.
  A read whose stages share a snapshot, `GET /api/v1/inbox`, `GET /api/v2/asks` or a list of the asks of an issue or a document, then runs whole once more in a new transaction without that statement, so its rows still come from one snapshot; any other read sends that stage again without it.
  A call to the listener itself waits until the transaction is over.
  This holds for `GET /api/v1/inbox`; `GET /api/v2/me/inbox` still reads that answer in a round trip of its own.
  It also reads when the failed deliveries of its replies were tried in one more round trip, where a reply on the page has one.
  A connection that has not run a stage's texts yet prepares them first, in one round trip more for that stage.
  At a cut, a stage also sends its statements as one batch, between the begin and the rollback of a read-only transaction where the read holds none.

- The ask lists, the Inbox and My threads show their rows, and the event log (`GET /api/v1/events/log`, `GET /api/v2/events`) its recorded plans, by the access that chose them (`core.WithSnapshotViewer`, `core.SnapshotViewerOf`, `core.EventLogSelect`), because the caller's access can change after the request first read it.

- A references read loads the nodes at the far ends of its edges in one round trip: `internal/dispatch/refs` queues one statement for each kind of node and sends them as one batch (`nodeRead`).
  So a loader queues exactly one statement, and what a node needs of another node, such as the parent of a lens, comes from that statement.
  A caller whose connection has no `SendBatchInOneTrip`, such as a plain transaction, runs the same statements one after another.

- An issue's reference summary and the pages of its mentions (`refs.ClosureSummary`, `refs.ClosureMentions`) decide which nodes the reader sees before they load one, and load only the rows they answer.
  Finding the links and deciding on their nodes still grows with the issue's mentions; loading does not.
  The summary without its mentions (`mentions=false`, `refs.ClosureDeliberate`) is the exception: three partial indexes hold only the links set on purpose, so that read does not grow with the mentions that comments make.
  They decide it from the loaders' own statements: each loader says which node a row of its statement is (`nodeLoad.identity`), and the summary selects that alone from the statement.
  So a kind's access rule stands in one place, and a new loader states its identity or the summary refuses its kind.
  A row that does not load fails the answers that hold it, and every other answer still counts it.
  All statements of one answer read one snapshot, what the reader may read among them, so a count and its rows agree, and neither the issue nor a row stands under a grant the reader lost before.

- Text decoding in an unnamed one-trip batch, which is one at a cut, depends on PostgreSQL's date/time, interval, bytea and float output formats, so `PoolConfig` and `ConnConfig` establish those formats at connection startup rather than adding a statement to each batch.
  `TimeZone` and unrelated startup parameters, including `options`, retain their configured values.
  PostgreSQL applies options before named startup settings; `ISO` preserves the DateOrder then in effect, not a database or role DateOrder applied later or a named DSN DateStyle that setup replaces.

- `GET /api/v1/issues` without a page and `GET /api/v1/projects/{key}/artifacts` send their lists in blocks, except at a cut.
  Each block leaves without the `origin` and the `project` of an agent that its reader does not see, so the layer that takes them out of every other answer lets these blocks pass (`StreamOriginsFor`, `internal/dispatch/api/core/stream_origins.go`).
  The Legion daemon of a project that the reader does not see is the system actor `dispatch` in a block too.
  The list asks which agents its reader sees in its own transaction, since many lists that each waited for a second pooled connection could wait for each other.
  After a question about origins that fails, the list asks no more of them, and it hides the origin of every agent that it has no answer about, except the reader itself.
  Which holders of its routes and claims the reader sees is a question of its own; a block whose question fails reads `unknown` for them.
  Each block asks it, except in a list that picks its issues by their holders, which has asked about every agent before its first block.

- An unpaged issue list of 4,000 issues or more writes its first 50 issues early, since its readers wait for its first byte.
  The list of one priority does so only from 12,000 issues, since its readers wait for its last byte and the early block costs it one more planning of the statement that reads the values beside the issues.
  A list whose first block holds 500 issues or more encodes and compresses each of its blocks in two or three parts at one time, and its handler waits for all of them before it writes, so an issue of the first block that does not encode is still refused before the first byte.
  A list takes at most three CPUs at one time, so that it leaves most of production's to other requests.
  The last block gives the list's connection back before its parts start.
  The parts join into one gzip member (`wirekit.GzipMember`), since a browser ignores what follows the first one.

- Dispatch keeps the listener's answer, the list of agent sessions that judges each route, in one stored row that all its processes share.
  The reads of asks, `GET /api/v1/inbox`, `GET /api/v2/me/inbox`, the read of one issue and every issue list but a stream without `route_status` take the answer as it arrives; the server's background work stores it for every process.
  Both agents lists, `GET /api/v1/agents/states`, `GET /api/v2/agents/states` and the agent pods read wait until that storage has ended; after a failed store they answer from what the listener gave.
  The answer holds its session ids in both orders of the agents lists, sorted once when it is built.
  `GET /api/v2/agents` keeps the ids its caller may see, cuts its page from them and only then reads open asks and last activity, so those two reads name at most one page of sessions however many are listed.
  An issue-list stream without `route_status` also waits for storage before it opens its cursor, so a one-connection pool can store the answer without waiting for the stream's connection.
  A process stores one answer at a time and keeps only the newest answer waiting behind it; readers of a superseded answer wait for its successor's storage.
  A storage reader takes the answer it waited for if that answer was valid at its first query, and otherwise reads the stored answer again and waits for one that was fetched after that query.
  Before an ordinary fetch calls the listener, it reads the stored answer once more outside a transaction, so it makes no call where another process stored a newer answer behind a read's snapshot.
  Dispatch waits for that read and for each store only up to a limit: after the read's, the fetch calls the listener, and after the store's, the readers that wait for it go on.
  A read that meets a stored answer close to its expiry answers from it at once and starts the next fetch: it does so once the rest of the answer's 5 seconds is no longer than twice the time the last refresh took, and never in their first half.
  A fetch ahead of expiry calls unless a newer stored answer has superseded the one it refreshes, and keeps the database clock of the read that started it.

- `graph_nodes` and `graph_tuples` also hold each priority, step, plan, milestone and attestation, equal to its row in `priority_nodes`, `priority_tuples`, `workflow_nodes` and `workflow_tuples`.
  Triggers of these four tables copy each write in its own transaction, because two builds write at once and only a trigger sees the writes of both.
  Every reader and writer uses the four tables until the release that moves them, which asks for the proof of `graphstore.CopyStores` that both sides are equal.
  So no code writes a row of these kinds into the graph itself before that release.
  The comparison would find such a node, and give no proof, but it looks only at the numbers of copied facts, so a fact or a link written there would stay unseen.
  A copied fact's number is its old one with a distance added, so a number that is stored elsewhere still leads to it.

- The reads of the reference graph rest on rules that Dispatch's writes hold.
  A comment or an ask names a document, an ask and a comment of its own issue or project document alone, and a lens or a risk stands on a node of its own issue.
  A constraint, a lens, a finding and a risk get the project of the issue they stand under when they are written.
  A document of an issue is made in the issue's project, so whoever may read the issue may read its documents and their blocks.
  A document never changes its issue, its project or its slug, so its address and its blocks' addresses name it alone.
  Only a lens, a finding, a risk, a constraint and an interaction can be reserved for their author.
  Nothing that every reader may see stands under a node its author reserved.
  A file of an agent's conversation takes no comment and no ask.
  A read that loads a node tests a reservation on it, whatever its kind, and holds a comment or an ask on a conversation's file to that conversation's parties.
  The reads guard two other states alone that break one of these rules.
  A comment with no issue and no document, which a later build writes, resolves to no node, block, block text or short id (`ItemKind.andOwned`).
  A constraint, a lens, a finding or a risk that names no project and no parties and still stands on a node is shown only to a reader who sees every project (`storeSourceReadable`).
  A change that breaks one first gives each read of `internal/dispatch/refs` a rule for the state it adds.
  The first write of a document's block leaves out the block's `project` row and its `visibility` row in `graph_tuples` where the document's node already holds the same value.
  The document's rows then give the value, and the block's row of `graph_nodes` always holds both.
  A block can still have both rows of its own: one that an earlier build wrote, and one whose document had no node when the block was written, as in the backfill, which writes the blocks before the documents.
  This rests on two of these rules: a document never changes its project, and it cannot be reserved for its author.
  A change that breaks one of the two first writes the rows of that document's blocks.
  For a block with no such rows of its own, the document's `project` and `visibility` rows are the only record of what the block held in the past, so no change may delete or rewrite them.
  `census --store` compares both columns of each such block with the block's own newest row or, where it has none, its document's (`block_visibility_project`).

- A new row of `graph_tuples` leaves out its writer, `who`, where the event that caused it is stored and has the same actor, and that event, the row's node and a node that the row points to are all of one project (`store.TupleWriterLeftOutSQL`).
  Any other row keeps its writer, because a reader can be allowed to see the row and not the event.
  So read a row's writer through `store.TupleWriterSQL`, never from `who` alone.
  The event is then the only record of that writer, so no change may delete or rewrite an event that such a row names.
  An operator's reset of the event log (`truncate events restart identity`) takes those writers away, because `graph_tuples` outlives it.
  The numbers of the events then start again, so once a new event has the number that such a row names, the row names that event's actor as its writer.
  The first write of a block leaves out its first `live` state where it also writes the block's first `part_of` and its `in_document` row under one event.
  It leaves out that `in_document` row too where it has the time and the writer of the `part_of`.
  The `part_of` row then gives both.
  `dispatch_block_live_placement` answers which row gives the state.
  That row gives the join too where no `in_document` row of the block is stored before it, and the first one after it, if there is one, comes after a `gone`.
  A later row is left out only where it repeats such a row under the event of that `part_of`, which the table refuses for a stored row as well.
  Each other `gone`, `live` and `in_document` row is stored.
  For a block with no such rows of its own, its first `part_of` is the only record of them, so no change may delete or rewrite it.

- A link of the reference graph that has two names (`blockwire.RenamedEdges`) is one link, and `graph_edges` may hold it under either, because builds that state the view either way run on one database.
  `internal/dispatch/refs` tells such a link by its name and the kinds of its two ends, and gives every caller the older name.
  `/api/v1` answers that name, and `/api/v2` answers the newer one to a request that names it and not the older one.
  This translation (`refs/edge_names.go`) goes once the routes of `/api/v1` are gone and `/api/v2` refuses the older names.
  A `block[]` attribute may share a name with the graph's own links only where the pairs of ends differ (`blockwire.NamesBlockEdges`).

- `internal/dispatch/refs/node_edges.go` reads the links of a comment, an ask, a document and a component that their own tables hold from those tables, and the rest from `graph_edges`.
  A view in the place of a table keeps no index under a row policy, and a key does.
  So a change of what the view says of one of these links changes that file too.

- `graph_tuples` holds one row for each thing that an event says: the two ends, the kind, and whether it is asserted.
  The unique index `graph_tuples_repeat_key` keeps that rule with a digest of them, and a write that says a thing again adds no row.
  In the servers' Go code, only `internal/dispatch/graphstore` adds rows to the table.
  Each write of what an event says ends in one conflict clause, `repeatKey`.
  The clause names no column, no index and no constraint, so servers of two releases can write while one unique index takes over from another.
  A write that names one fails on each database that does not have it.
  The copy of the priorities and the workflow records (`store_copy.go`), and the triggers that repeat each later write of their old tables, name `seq`, the primary key, on purpose.
  The facts of a work record carry event 0, which `graph_tuples_repeat_key` leaves out, so none of them meets it.
  If one did, this clause would fail the write, and a clause with no column would pass over the fact.
  `ChangeNode` has no conflict clause for the same reason.
  The trigger on `comment_thread_follows` adds rows as well.
  It has no conflict clause, and first looks whether the link stands.

- A write that removes a block of a comment, a message or an ask deletes the links that the block held, in the same transaction.
  The reads of an issue's references and the counts of backlinks rest on that: they list and count each row of `comment_block_refs`, `message_block_refs` and `ask_block_refs` without a look-up of its block, so a writer that left such a row would have it shown.
  The rule does not cover `block_refs`, the links of a document's blocks.

- A write commits each event's static recipients and its mark in the event's transaction, so that the outbox and a keyed replay choose no recipient from later routing state.
  It reads them while it holds the lock of the event's owner, so its read of the sessions that wrote a document visits each different list of sessions once, by an index, and not each of the document's versions (`recipients.DocumentCreditsSQL`).
  Until the catalog reads that index valid it reads every version, since the same walk without the index reads the versions again for each list.
  Under the row policies it reads every version too, because Postgres takes no index there by a function that is not leakproof, such as this index's.
  An edit also records, under a negative `place`, a session that left the thread, or that only a document credits on a claimed issue, where an earlier mention of its comment has not reached that session.
  A mention of a role counts for a session from the first attempt that names that session.
  The outbox decides that copy by every attempt of the mention: it holds the edit while one can still reach the session, sends it where none did, and sends nothing where one did.
  A pending attempt of a role that names no session yet can reach the role's holder alone, or any session while the holder cannot be read.
  An edit with no mark follows the same rule.
  `events.NewBroker` records them, so no writer can forget to, and `DISPATCH_RECIPIENTS_AT_COMMIT=off` has the server, and each command that writes events, leave them to the outbox's lookups.
  The write reads an issue's route in SQL, where a route that does not parse names nobody, so the trigger `issues_route_parses` refuses to store one.
  A role recipient stays a role until delivery resolves its holder.
  The answers view reads recorded session recipients and pending mention or message intents from their commit; a role adds no session item until an attempt reaches its holder.
  An event with no mark keeps the lookup path, whose record names each session that a copy reached, and every process with the role `api` catches up the older publisher's recorded session destinations before serving and throughout its life.
  Each pass looks up the recipients of an event with no mark again, so if a publisher is killed between a send and its record and the route changes before the next pass, a late copy can follow a newer event to the same session.
  That ends once every waiting event has a mark.
  The lookup path writes a recipient row of a session only once NATS has confirmed its send.
  Where a fast batch's answer is that confirmation, it writes the row only while the batch's take still holds the publisher hold, since a later take may have sent the event again.
  Each row of an event about a comment stays for good, whoever wrote the comment.
  A row that is written with its event says that the event goes to its addressee, and why, and only `published_destinations` says that a copy arrived: a session whose row has a negative place gets none where a mention brought it the edit.
  Once an event is published and a day and an hour old, the maintenance pass deletes its mark and each other session's row that no person's words made.
  It deletes another role's row once a day and an hour have passed since the event was published.
  A trigger writes the comment's id into the row (`comment_id`), so that a build that does not know the column writes it too.
  While its event stands, a second trigger keeps a row that has a `comment_id`, with no error, so a statement that deletes one answers `DELETE 0`, and who must delete one sets `comment_id` to null first.
  A session's row of a person's words that is older than the first trigger can have no `comment_id`, which no reader needs yet.

- Each statement of the Go code that writes an attempt's row in the queue (`delivery_intents`), or the notice that its kept copy ran out (`kept_delivery_expiries`), locks the attempt (`comment_deliveries`) first.
  The whole order is the issue or document, the post, the attempt, the row in the queue, the publisher hold; `internal/dispatch/store/README.md` ("The locks of a delivery attempt") says how a write takes it.
  So a relay, a Stop and the end of a kept copy wait for one another in one direction, and a trigger can carry a write of the queue to its attempt without a deadlock.

- `internal/dispatch/graphstore` declares each kind of link and each type of node that Dispatch's Go code writes to the graph (`kinds.go`), and its writing functions take nothing else.
  A kind that a migration writes in SQL is outside these declarations.
  The links that triggers and the copy job bring from the tables of the priorities and the workflow records are declared all the same: `TestEachLinkOfTheWorkRecordsIsADeclaredLink` (`checks/graph-kinds`) reads their names from `prioritystore` and `workflowstore`.
  Code of another package can name a declaration but cannot make one: a Go string is no `LinkKind` and no `NodeType`, and a write that asserts a link of an empty kind, or a node of an empty type, is refused.
  A withdrawal states nothing, so its kind is not checked.
  `DeclaredLink` and `DeclaredType` find the declaration of a text that a request or a row holds, and give every other text the empty value.
  Another package gives a write text that no declaration names in two cases alone.
  `WithdrawnLink` names a stored link that the write withdraws, because a newer build can have stored a link whose kind this build does not declare.
  `SchemaLink` names a link of a field of the installed block schema, because the store can hold a newer block schema than the build that serves it, and a save of a document that uses such a field must pass.
  `TestEachCallerThatNamesAnUndeclaredKindIsListed` (`checks/graph-kinds`) lists each call of these two, with its function and the source of its text, and each place in `graphstore` that makes a kind or a type outside `kinds.go`.
  Where `graphstore` reads a stored node, it takes the node's type from the row with no lookup, and a write gives the row that type again, so that a newer build's type stays.
  The attribute of a tuple that states a value stays text.

- Keep an index through the release that stops reading it, since a process of the build before may still serve beside it and read it.
  Retire it in a later release only after the deployment proves every build that needs it has stopped (`internal/dispatch/store/README.md`, "Retired indexes"); the retirement worker does not check process builds.
  Run retirement outside migrations, since a concurrent drop can wait for transactions and maintenance on the table; it cannot retire an index that backs a constraint or is on a partitioned table, which PostgreSQL does not drop concurrently.
  A database rebuild must exclude `store.RetiredIndexes` and each `<partition>_hnsw`: rebuilding a retired index wastes the build and can deadlock with its concurrent drop, whose older snapshot the build waits for while the drop waits for the build's table lock.
  An index that no release reads, such as `<partition>_hnsw`, the one graph of every kind on a partition of `meaning_vectors`, can go in the release that stops building it.

- The release path runs no marked build on a table larger than the store's bound, 64 MiB: the store's migration runner records every such build as owed, unless the release retires its index, and a background job of the processes whose roles include `worker`, one at a time under an advisory key, builds it (`internal/dispatch/store/background-index-builds.md`).
  The runner cancels a background build or drop, or a `VACUUM` of the HNSW freeze pass, only where it blocks a relation lock that a migration waits for or is refused, or that the vacuum after a baseline needs, so a long build goes on across a release that does not need its table.
  Boot and migrate leave an INVALID search index to the background task, since dropping it can wait behind the transaction whose snapshot held its cancelled build.
  Cancellation requires the job's `application_name` and any key of its give-way list, the owed, search, meaning-vector, graph-build or retirement key or the freeze pass's work guard, because a role or database default can give any session that name.
  Within the run's retry budget, it tries again every attempt that lost a deadlock, whatever the other session, since a retry cancels nothing; only a build within the step's budget is recorded as owed instead.
  Each `bm25` build sets its own name before reading the migration run's shared session key, so no watch cancels it and no second build starts while a run tries.
  The run holds that key outside its pool through retry pauses, renews the session every 20 seconds and sets a 60-second idle timeout.
  A failed migration that still meets a `bm25` build names it and the other `bm25` builds still owed.
  The job, the search and meaning-vector index builds and the index retirement each take their own advisory key, and each defers where another session holds one of the keys that it reads.
  `internal/dispatch/store/background-index-builds.md` says which keys each of them reads, and why.
  The search index build takes the meaning-vector build's key and the retirement's key rather than reading them, and holds them while it builds, because a process of the release before reads no key before its own meaning-vector build or drop.
  Every process's overdue check reads the store's declarations of each marked build and each search or meaning-vector first try (`index_build_declarations`) beside its own owed set.
  A first-try row has version zero and goes once the catalog reads the index valid; a migration declaration stays until the index retires, or until a run of a set without the migration's file finds the index built.
  A meaning graph's first try is its first turn, and while graphs wait and none has had a turn, the check keeps one such row for their queue, so a long queue that moves is silent and one that stands still is not.
  Readiness waits until the database records every migration of the build and every version that its baseline covers and it holds no file of, and the runner records an owed build's migration before the job builds its index.

- An empty database gets, inside its newest baseline, the index of each marked build that the baseline covers and that no migration it covers drops, so the runner neither declares nor owes that build there; on a database that records versions the runner records such a baseline without running it, and a covered build whose file the set holds stays declared and owed as the database holds it.

- A migration runner reads its embedded set with `pgmigrate.LoadBuilt`, which does not parse a non-transactional migration's statement with libpg_query: compiling libpg_query's WebAssembly module costs about 1.7 s of CPU and 220 MiB of heap in a process, and about ten times that time under `-race`.

- A finished one-time fill leaves the server before a later release drops its progress table, because earlier builds still read that table during a roll.
  Versioned or fingerprint-driven fills that can become owed again keep their runtime code.

- A lock-only wait through the store's lock-wait helpers, or through a take of the advisory-lock registry (`internal/dispatch/store/advisorystore`), lifts the session's default statement timeout and keeps any other bound its transaction set; a bound equal to the session's default reads as none and is lifted.
  The lift also has the wait check each second that its client is still connected, where no `client_connection_check_interval` is in force, so a wait whose cancel is lost ends once its connection closes and gives back its transaction's locks; the statements after the wait keep the check they had before it.
  A lock wait that a bound of its own ends, as a write's wait in the turn line whose time is limited (`store.QueueBoundedLockWait`), sets that bound and the same check in one statement before its lock, and gives both back after it.
  A statement that takes a lock and also reads or writes rows keeps the bound it runs under, unless it goes through a helper, as the read of a pull request's kept attribution (`keptHeadRead` in `internal/dispatch/delivery`) and the touch of a search upkeep slot (`search_upkeep_touch_slots`) do.
  A lock that a trigger takes keeps the bound of its statement.
  A batch prepares under that lift unless a closed scalar expression or a complete reviewed query template proves preparation relation-free; spelling a schema alone does not prove which overload PostgreSQL selects.
  A session-lock wait parses its reviewed lock statement only after executing the lift, in one unprepared extended-protocol batch whose implicit transaction restores the bound when it ends.
  The doc comment of `store.ExecSessionLockWait` names the three forms that a session's wait accepts; a batch recognizes the first two.

- A document's room state, its history generation, its head and whether it was removed, is a row of `doc_room_state` that the transaction changing the document's stored history writes: a browser append, an API write's appends, a prune's checkpoint, a rebuild, a history delete and a removal.
  A prune, a rebuild and a history delete raise the generation once, and a room that reads a higher generation than the one it loaded closes and loads again, since the bounds of the stored versions cannot tell every new history from the old one.
  A write keeps the generation of its fork through commit and publication, because equal version numbers do not make a resident room of an older generation a source for its cursor, classification or loss verdict.
  Readers take the head from the stored history, never from the row, and keep the bounds check of the stored versions beside the generation.
  The row takes its keys from its document as that stands now, and it outlives the document, so a removal writes the row before it deletes the document.

- A person's rebuild keeps the text that the stored updates give as one encoded update, and reads the text's comments from that update again where it needs them, so that the document of the old history does not stay in memory while the new one is written.
  It holds the lock of its issue, or of the document where that has none, while it reads the stored updates, so other writes there wait for that read.

- `docs.LoadBeforeLock` names what an edit prepares before its transaction, and `store.Pool.BeginInTurnLoading` runs that as a step of the edit's turn, with no connection held by the turn and no lock.
  The edit loads and renders the stored document, or copies the open one, and reads its tree.
  An edit waits in the one queue of its issue or document from its arrival, and loads once it may go.
  Two edits of one document never load at one time in a process: the later one waits until the earlier one's turn has ended.
  While an edit loads, neither it nor a write that waits for its document holds up a later write of the issue that needs none of their documents, so a message can pass them; after the load the edit goes on in its old place.
  A write that waits for one document and needs another keeps its place at both, so a later edit of either waits behind it.
  Each other write that changes the document waits for the load too, such as an upload, a removal, a comment that quotes the document or a reply in its thread.
  A load is no wait, so no limit ends it, and the wait's measure leaves it out.
  A load error ends the turn and is the edit's answer.
  An open document that holds an update which waits for a missing one is copied under the lock, because only the document itself can take the missing one.
  Where the stored rows of a closed document give more items than an edit can own, the edit's load answers a clone that joins them (`editDocument`).
  Where the history holds such an update, or the clone still has too many items, the edit folds that history before its lock (`foldedDocument`).
  No copy holds a page's update that waits for a missing one, because the store keeps it apart as a guarded range (`doc_guarded_ranges`), and a newer row brings it once the missing one is stored.
  So such an update makes an edit load again under its lock only where it was stored after the edit's load.
  A copy whose room keeps no rendering under the served block schema is rendered before the lock too.
  An opening that runs again keeps what the edit prepared, but `ApplyOps` writes into it, so a second run of the edit itself after a schema install loads its own.
  Under the document lock, a preload's generation and stored history bounds must still identify the same history before newer rows can be applied to it.

- Under the lock, an edit takes only what changed since its load or its copy.
  Of its tree it then reads again only the top-level blocks that the change touched (`pmdoc.ReadUnsharedAfter`).
  It reads the whole tree again only after an install of another block schema, and where it copies the open document there.
  After its write it reads only what the write made or changed (`pmdoc.UpdateEditedDocument`).
  It reads the whole tree there where that read is in doubt: the block schema changed since the tree was read, the tree was not read from this copy, what the write left breaks a rule, or another change came with the write.
  A guarded `delete_row` or `delete_column` is checked in the tree of the copy that the edit then changes.
  Where the open document has changed or closed by the end of that check, the edit takes the same copy up again and brings it up to date a second time (`returnCopy`).
  It does so too with a copy that came from the store, where an open document now holds all that the store holds, because a page can have typed there since.
  An edit that adds a row or a block also reads back there the blocks that it changed, or the whole document (`pmdoc.RefuseMisreadWrite`).
  A loaded document then splices its earlier rendering, and renders whole where the splice declines; a copy takes the rendering that the room keeps for the same position.
  Where the document's room has closed by the time the edit has the lock, or is behind the stored head, the edit keeps its copy and takes the rows stored since, as it does with a loaded document.
  A copy before the lock does not drain the room as a fork does, because a drain can schedule a settlement, which belongs to the write under the lock.

- An edit follows the open document from before its copy until it takes the copy or its request ends: the room hands it each commit with its position, in order (`roomRendering.follow`).
  Under the lock the edit takes the room's position and applies the commits after its copy's position up to that one.
  What a page types after that position is concurrent with the edit, so a page that keeps typing never makes an edit start again.
  An edit follows at most 1 MiB of commits.
  After more, after a page's edit that waits for a missing one, and where another document is open than the one it copied, or its copy came from the store, the edit asks the open document for what the copy lacks, by the clocks that the copy holds (`differenceFrom`).
  That difference and the position are two reads of the document, so the edit follows the commits between them and applies those too.
  A document that holds an update which waits for a missing one gives no difference: the edit copies it under the lock.
  The edit reads the position of the text's authors under the lock, before it takes the later changes, because text typed after its copy must still be credited to the person who typed it.

- An edit that takes its document past the number of items which one update can hold is judged on a clone of its own document (`liveWrite.joinTypedText`).
  A document that took in text one letter at a time holds one item for each letter, and that clone holds one for each run of letters that still stands.
  Where the clone still holds too many items, its deleted text is joined too (`joinedCopy`).
  It is joined only there, because compaction reads a history before and after it joins the deleted text, and keeps the join only where both read the same (`mergeDeleted`).
  A load joins the stored rows' text in the same way (`fold`), so the items of an edit are counted as the next load counts them.
  So neither a load nor another copy of the open document is needed for that decision, and what a page typed after the edit's copy does not get the edit refused.

- A committed fork supplies a loss verdict only when no room shadow measured an update on it, none can any more, and the stored generation, head and delete count still match; otherwise the verdict reads the current room or stored document.
  A shadow that measured an update stays recorded as such even when a failed apply or release clears its document, since earlier unstored page updates may already have changed the fork.

- A copy can hold text that a page typed and the store has not taken yet (`roomInstance.storedThrough`).
  The edit then stores that text first, from the open room's own list and under the names of those who typed it (`storeCopiedText`), and the page's next save leaves it out.
  Where the store refused or lost some of it, or the copy holds a repair by the server that is not stored yet, the edit lets that copy go, because a refused text must not come back through a copy: it copies the document that is open by then, or loads the stored one.
  Any other copy that no longer fits is let go before the edit copies or loads again, so one edit never holds two: one of a history that was replaced, or one with items or deletions that wait for a missing one.
  Under its lock an edit loads its document, copies the open one or renders the whole of it in the six cases of `accesslog.EditCase` alone.
  Its request line names the case, so a way to that work that names none hides a slow edit from whoever reads the log.
  An edit whose transaction PostgreSQL ended for another write runs again, and its line names the case of its last run, since an earlier one stored nothing (`accesslog.StartEdit`).
  Each case costs at most one load or one copy and one render, and a second load only where the history that it loads there holds a waiting update, or too many items also once they are joined, or where a second case follows the first.

- Before an edit copies an open document, that document takes the rows stored after its own (`internal/dispatch/docs/room_door.go`), which cost the edit only their bytes.
  An open document whose history was replaced is passed over, and its close is asked for after the edit, since a close under way refuses writes.
  The step first waits for a failed room to close: inside the transaction an edit cannot wait for it, because the close needs the document lock.
  An open document takes the rows that land between the load and the lock under the lock, and never from a transaction that already wrote to the document, because its rows are not committed.
  The broadcast of those rows outlives the edit's request, because the open document holds them by then, and a client that leaves must not fail the document for every page on it.

- Before its version is stored, an edit asks the open document whether each block and text around what it wrote still stands there under the same block id (`lossCheck.standsIn`).
  A page cannot know that text yet, so it removes it only with one of those.
  It asks the same of the changes that the document's owner, another process, has not stored yet (`lossCheck.standsAfter`): it applies them to its own copy, looks, and takes them back, so the copy is afterwards what it was before.
  Where one is gone, or where a change waits for a missing one, the edit merges the documents and compares the text, and a write that lost text is refused.

- What an answered, resolved or retracted ask asks does not change: the settlement writes the decided words back into a block that asks something else (`reconcileAskBlocksWith`).
  A paragraph or an option that still has its decided words stays as it stands, and the others come back from the newest of the ten latest versions in which the ask read as decided (`wholeDecidedAsk`).
  Of an option that still stands only the line comes back, since what stands under it is no part of the decision and can be somebody's new text, or an open ask; an option that is gone comes back with what stood under it.
  An item is still the option of its words, else of its label or its description, else of its line's block id, else of its place (`standingOptions`): Enter at the start of a line leaves the id with the empty item, and an upload gives a changed line a new id.
  By its block id or its place alone an option is not certain, so what was under it comes back too.
  An option that somebody added goes, but its line alone: what stands under it goes to the option before it, else to the one after it, else behind the ask, since one Enter in a line hangs everything under that option on such an item.
  A typed block that stood under an option and now stands elsewhere in the document stays there, and the option comes back without it and without a list or quote that it leaves empty (`dropTyped`): a second one would be a second question to a person, or a second task.
  What the write would be refused for does not come back, since each settlement would be refused again and the document would never settle: the plain words come back in its place (`pmdoc.RefuseUncreatable`).
  An edit that changes such an ask is taken, and an agent's answer names the answered asks whose words will come back (`answered_asks_reverting`).

- The decided words of an ask come back under their old block ids and with the comments on them, where that is certain: a link or a comment that follows a wrong one lands on other words, and neither a version nor the ask's row holds an id or a comment's mark.
  A block takes its old id from the block index, as that holds it up to the version, since a large document or an upload that changes nothing is indexed later; a list item, which the index does not hold, gets a new one.
  Blocks of the same words take the ids that are left in the ask only where there is one for each of them.
  A comment, an ask or a suggestion takes its place again where its quote stands once in the block that comes back and once in the block it stood in, where that one still stands; else it reads orphaned.
  The block that comes back must be the one it stood in at the version that the block comes from; its position decides only where no event tells that block, and never for an option that only its place tells.
  One that was orphaned already in the version from which its block comes back, or whose quote has changed since, stays orphaned too: its quote can stand there on words that it was never on (`asof.AnchorsAtCut`).
  The server gives its own marks their row's id, but only the mark itself says which kind of suggestion a page made, so such a suggestion whose mark is gone stays orphaned.

- A settlement puts the decided words back before it reads the asks of the document (`putDecidedWordingsBack`), so it opens, keeps and retracts asks by the text that it leaves: a question that comes back with its option would else be asked of nobody until the next edit.
  Where an edit between the settlement's read and its write moves what this rests on, the paragraphs, options and readings of the ask or a typed block that comes back, the whole settlement ends as overtaken and plans anew (`errPlanOvertaken`): its version, its events and the asks that it opens or retracts all belong to the document that it read.
  A run that another one is sure to follow, since the copy lock was busy or an edit or a block schema install overtook it, stores the block ids it gave and leaves the anchors to that one (`storeWithoutRepairs`): judged against the document without the decided words, a comment on an option that comes back would be published as orphaned and then as back.
  It still writes the block of a row whose block id stood twice, and makes a closed row in doubt an orphan: its stamp took the marks off all other places, so no later run can tell them.

- A settlement decides the places of the comments before the decided words come back, so the refresh of the rows looks once more for a comment that was in doubt, with the block that its row names: its mark can be back with its option.
  The write that brings the words back decides once more on the text it leaves: a changed word that somebody moved out of an option has no place once the option holds the quote again, and loses its mark in the same settlement.

- A page that holds part of a document gets everything it missed in one message, however long, and a page that holds nothing gets the document in messages of about 64 KiB.
  An editor reads the document after each message: with a change cut in two it deletes a block whose content is still to come, and the deletion is stored as the reader's edit.
  A page that opens a document first builds its editor once the whole document is there.

- A page that holds a history that Dispatch replaced is closed at its first message, before its text arrives, and its browser then opens the new history.
  The server decides it by two readings of the page's state vector: a client that the replacement recorded in `doc_retired_clients` and that the room does not hold, and a page that shares no client with the room.
  The second reading is needed because, once updates are folded, one stored update can hold every old client, and where that update does not decode the replacement can record none of them.
  Neither reading uses the history generation of `doc_room_state`, because a page sends the clients that it holds and not the generation that it loaded.

- No copy of a document that the server works on, the room included, deletes a format mark that covers no text after a change from elsewhere (`bootstrapLoadedState`, `documentCopyOptions`).
  ygo can do that after each update, but the word of such a mark can be in the next one, and would then be stored without its bold, its code or its link.
  A mark to spare shows nowhere, and later edits of the text remove it.
  A page that leaves such marks alone needs a server that does too: the server tells no page what it deleted, and a page that puts a mark back onto a deleted one stores nothing.

- An empty line can hold a Yjs text with nothing in it, and each page that types there writes into that text.
  The document's tree has no node for such a text, so the server's writer counts it nowhere (`isEmptyText` in `internal/dispatch/pmdoc/update.go`).
  If the writer took it for a difference, an edit above the line could write another line's words into the text, and what a page is typing there would stand in that other line.
  An empty text is kept while it is the text of an empty place; where words follow it directly, those are the text.
  So a write that deletes the line break between an empty text and words deletes the empty text too: two people who type at once in a line with an empty text in front of its words find the whole line twice.
  Where a line is stored like that already, the writer changes the words and leaves the empty text, since a page that types there can move the whole line into it at that moment.
  The writer puts words into an empty text only where the line holds nothing else, and otherwise into a text of their own in front of it.
  A page can delete an empty text that stands beside other parts of a line at its next key there, and the words that it holds with it.
  Neither the server nor a page writes an empty text into a new empty line, so the words of two who begin to type there at once can stand twice.
  With one text for both, an edit of the line, such as deleting a picture beside that text, takes away the words that are still on their way into it.

- The stored history decides what a document room holds, and a message between processes is only a hint to read it.
  Each process stores the updates of its own browsers and offers the stored rows to the other processes on the room bus once the commit has returned.
  A room applies offered rows only at its own history generation and where they follow the rows it holds, and otherwise reads the stored rows.
  Publishing only adds to a bounded queue, which drops what does not fit, so no save waits for the bus.
  Each process rereads the stored state of all its loaded rooms and room records every 10 seconds, so a room follows a change whose every message was lost within 15 seconds while Postgres answers.
  A reread that fails is tried again within two seconds instead of at the next interval.
  At most eight rooms do that work at once, and a room that waits for a settlement gives its place to another; a room that needs the same document's lock still waits for it.
  Lock attempts use at most eight connections, and at most six of them retry, so retries never hold every place.
  Catch-up reads use the rooms pool, so a settlement holding a shared connection cannot form a cycle with a catch-up holding the room lock.
  A caller takes its connection before the room's catch-up lock, and never waits for both at once: where it finds the room busy, it gives its connection back before it waits.
  So the callers that wait for one busy room leave the rooms connections to other documents, and a settlement, which waits for that lock with its transaction open, never waits for another read to reach a connection.
  Those callers take turns: a caller that waited holds the lock for a moment to learn that it is free, and without turns that moment could fail another caller's attempt again and again, so that neither reads.
  A settlement does not wait for a turn, because the caller whose turn it is can wait for a connection.
  A write waits at most one second in all for an open document that another catch-up holds: before its lock, under it, and after its commit, where it looks for its text.
  An edit never waits for it under the lock: it adds the rows that its copy lacks to the copy, and without a copy it loads the stored document.
  A page waits at most one second too, for an open document that lacks stored rows and for its own read of them, and then joins it as it stands and asks for the catch-up, because a signal of another server can be late or lost.
  Before the commit it then loads its document itself, and after it, it reads the stored document, so a catch-up that hangs delays an edit and does not stop it.
  Each try of an issue's close has that one second for all its documents together, because it holds the issue's lock while it waits.
  A write whose second is spent still uses the open document after its commit if nothing holds it at that moment, because a read of the stored document decodes all of it.
  The queue of that work holds at most 1,024 rooms and issues, or 24 more than the documents that the limit on their memory can keep open when that is more: a change that finds it full makes the process reread all its rooms, and the rooms that a reread finds out of date go in as places come free.
  The room of a retired document closes as soon as it loads, unless a settlement loads it: the settlement needs that room to store what the document still owes.
  A settlement that finds its document retired or deleted closes the room when it ends without an error; after an error the room stays for the next attempt, or until the reread closes it.
  Neither a message nor a reread writes the document's editor.

- State changes and document queries use only the room bus.
  A close or reopen written by SQL alone sends no signal, and the stored-state reread finds it.

- Cursors and presence use only the room bus while it is connected, except when answering another process's marked outage.
  A disconnected process sends awareness only on Postgres with the outage mark, through the shared pool.
  Every login that can connect to the database can listen and send there, so each message is sealed under the room bus's keys (`docs/awareness_seal.go`).
  A planned renewal of its NATS login is no outage for its first 500 ms: the process holds its awareness until it is connected again, because each renewal would otherwise have every other process answer on Postgres for 25 seconds.
  A connected process that hears the mark sends the states and awareness queries of every room on both paths, without the mark, for 25 seconds after the last marked message, so its replies do not extend the outage.
  A disconnected process renews the mark for each open room every 15 seconds, asking available rooms before retrying rooms whose state is locked.
  Each process sends its Postgres awareness one message at a time, so it takes at most one shared-pool connection for that work.
  Browsers renew their states every 15 seconds, and Postgres awareness falls silent within 30 seconds after recovery.

- A document has at most one owner, the process that may compact, prune or rebuild its stored history: the `doc_room_state` row names it beside a fence, which rises each time a process takes the document.
  Each of those writes checks the owner and the fence in its own transaction, so a process that has lost the document replaces nothing.
  A rebuild refuses a document whose owner changed after the rebuild read it, except where this same process took the free document or gave it up.
  Another process can have that document open for a moment even so, because a process opens a document before it takes it; the store then takes an edit from its room, which holds the replaced history, only where the edit fits the new one, and the room closes.
  An append and a history delete need no ownership, only the document's room lock.
  A process takes a document from another owner only when that owner has no responder on the bus; a timeout, or a lost connection of its own, does not show that the owner is gone.
  Shutdown reserves time within its caller's deadline for ownership release and the final bus flush, and stops new ownership takes before releasing held claims.

- A process that cannot reach the room bus refuses to rebuild a document that it owns, because it can have missed a browser on another process.
  A server that runs without NATS has no other process, so it rebuilds a document that it owns.
  A document without an owner may be rebuilt.
  The rebuild that a person starts is refused beside a process of another build, whoever owns the document, because that process can take no notice of the replaced history.
  It compares the builds of the live processes two times, before it reads the stored history and before it writes the new one, since a deploy can start between them.

- A question about what other processes hold of a document waits for the document's owner alone, and a process that is the owner asks nobody.
  The owner also reports a browser that it hears, through awareness, on another process, and a rebuild is refused while one is there.
  A rebuild also refuses a browser heard by the process making the request, even when that process does not own the document.
  It looks for such a browser again once it has taken the document, since one can come while the rebuild reads the stored history or waits for its own process to give the document up.
  An outage mark counts as such a browser in the document that it names alone, so one process's outage does not hold off the rebuild of every document.
  A holds question carries the ownership fence its asker read, so a late question releases no later claim.
  The owner remembers each judged or refused holds question for two minutes; a repeated question or a full history releases nothing.
  A question lost before the process read it counts as late, not as repeated.
  A browser that announced no awareness is not heard, so the report can refuse a rebuild and cannot prove one safe.
  Each room keeps at most 8,000 remote awareness replay records; at that bound, a refused live client still counts as a possible remote browser until its awareness expires.
  For each sender whose message was refused, it retains the highest refused order for two minutes, so a replay cannot restore a client once record space is free.

- An update that a process measured as no change of content is stored as one only where the process had then taken in every update that is stored before it.
  A settlement writes a version only after an update that changed content, so a wrong "no change" leaves text that no version holds; a wrong "change" costs one comparison of two texts.
  Where a person made such a "change", the next version names the people who then had the document open for writing in that process: where the update puts in text or a block, or changed the text of that process's own document.
  An update that waited for a missing edit was measured on no document, so it names them also where it sets a mark or takes out more than the values that it sets can replace.
  An update that only sets attributes, as a page does by itself for a heading's id, names nobody.

- Both builds in a roll must support the room bus, the room state row and its owner fence.
  The rollback floor in `docs/site/src/content/docs/dispatch/server/processes.md` keeps out a release that lacks one of them.

- A settlement keeps its room open from its first change of the room until that change is committed or given up, so the room cannot close and load again without the change.

- No document room writer holds a session advisory lock on a pooled connection, which a transaction pooler cannot keep: a snapshot, a history delete, a compaction and a room's batch of browser updates take a transaction lock in their own transaction (a routine compaction only tries for it, and leaves a busy document to a later pass), and a prune, whose two transactions share one lock, holds its session lock on a connection of its own, one prune at a time in a process.
  The lock key is `hashtext` of the room, the key the build before takes, so the writers of both builds exclude each other.
  A transaction lock passes on at the commit, so a writer's versions are in flight on its room's cursor across the commit, and a decision under the document's lock waits until every recording lands or drops; each recording keeps the cursor that received it, including one transferred from a load.
  A commit that fails its room does so before it lets go of the room's state, which a waiting request takes after the document's lock, so a request that waited behind that commit is refused, or reads the document as it is stored, and keeps no block id that the store does not hold.
  A browser's own save takes only the document's lock and can fail the room later, while a request is between its read of the document and its flush.
  An issue's close copies each of its changed documents before it flushes the first, so a save of one can also fail while the close waits for the lock of the next.
  The save marks the room failed before its edit leaves the queue, so the request and the close look for that mark after each flush and are refused.
  The room can also close between a request's read of an existing comment or ask mark and its join of the document's write, so a write that copies another room, or the store, reads the mark again from its own copy, and answers `503` where the copy lacks it.
  A write that copies the room the request read keeps what the request read, so a later refresh of the anchor records each move of the mark since.
  Where the room is behind the stored head, that copy comes from the store alone, so a comment or an ask on a mark that the room has not saved yet answers `503` with no failed save, and a repeat that finds no mark yet answers `409 ANCHOR_MISSING`; neither answer is kept under the request's key, so a repeat succeeds once the mark is saved.
  A room's batch sends its writes before it takes its room's state, since a write can wait for a lock for much longer than the commit's bound, up to the role's statement timeout, and a stopping process needs the state to close the room's sockets; the batch holds the state for its commit alone, under a bound of its own, so a dead connection cannot keep it.

- Compaction reads the document in a Snapshot and holds no room lock while it folds.

- A read of a document asks for the document's stored head, or for the stamp of a cached one, on a pool that no load of a whole document uses (`store.DocumentChecksPoolSize`), because a load holds its connection for as long as it folds the history, and a short read behind it would wait as long; a read inside a write's transaction asks for the head on that transaction.
  A holder of one of its connections runs one statement or one read-only batch, waits for no lock and takes no other connection, so the pool cannot deadlock.
  A read of an open room that stands behind the head fetches the newer stored updates on that pool, gives the connection back and only then decodes them, because the decoding is the slow part and would keep other reads' checks waiting.
  As many such reads as the pool has connections hold rows and decode at one time, which bounds the memory they take; a read that needs the whole document gives up its place before it loads, since that load can wait for the rooms' pool.
  The rows go onto a copy of the room, so the read leaves the room to its catch-up and sends no peer anything.
  The copy is made before the rows are fetched, so an edit that this process stores in between is among them, with each row of another process that came before it.
  The copy is judged after it holds the rows, because a room can refuse an edit or fail until then, and a failed room keeps its edits until its eviction; where the room holds unstored text, the judgement first waits for the commits under way, because until such a commit ends nothing says that the database refuses it.
  A read that loads the whole document instead adds the room's edits that were not stored before the load, but none of them once the room has refused an edit or failed, by the same judgement after the load: a refusal or a failure is marked before another reader can see the list without the edit, so the mark is read after the list.

- A settlement counts the items a document would hold before it writes into its open room, at every size, because no reader loads a document past the items that ygo decodes in one update.
  Where the write does not fit, or an edit lands after each of a few counts, it writes nothing: the settlement stays owed.
  A settlement whose repairs then do not fit, or that edits outrun in the same way, stores the block ids that it wrote into the room, because failing the room would close the document for everyone in it.
  It also stores the author it chose for each question it would have opened, with or without new ids and in place of another author stored before, because the next settlement would credit the question to whoever edited last, or to whoever typed an earlier question under the same id.
  The resumption of owed settlements leaves a document that had no room alone for ten minutes, because each try opens the document's room, and an edit that must rebuild the history is refused while a room is open.

- An edit that adds a question which the document did not hold under that block id replaces the author stored for the id, in the append of a browser's edit and in the transaction of an agent's.
  Rewording a question, or making an unreadable one readable, leaves the author.
  An edit that removes a question leaves the stored author too, until the next settlement, which can put the question back together with an answered question's option that held it.
  A settlement, a close and a write that gives a question a new id take the author from the edits that the room has not stored yet, and then from the store.
  They take another author from the room's memory only for an id that the store cannot hold, because another process can have written the question anew since the room last saw it.

- A setting is a row in its `cmd/dispatch/settings_<feature>.go`, never an `os.Getenv`: the configuration reference is generated from that table.
  A module's part of the boot configuration, its fields and the reading of its settings, is `cmd/dispatch/boot_config_<module>.go`; `boot_config_core.go` and `boot_config_features.go` call the parts in their order.
  A boot stops at the first setting that it refuses, and only `config check` names every faulty one.

- The stored settings for new issues can name a session that some callers may not see.
  Their read withholds the session from such a caller, as the list of agents does, and a save with no session by that caller keeps the stored one and does not say so.

- The test-gated Dispatch serving and migration paths and plain seed executable accept a separate explicit root PostgreSQL application name.
  The store applies that typed option once after DSN, environment and service expansion, without rewriting the connection string or opaque startup options.

- A route is one route file, in its subject's package under `internal/dispatch/api` or in `api` itself, whose declaration states its policy; its module's defaults fill each policy field the declaration leaves at its zero value.
  A new route is a `/api/v2` row file, or a `route_api_internal_` file where the call stands under `/api/internal` alone, and only a test hook is a new `/api/v1` file.
  Its caller answers stand in `internal/dispatch/api/testdata/caller_answers/<subject>.json`, or in that folder's `frozen.json` for a `v1legacy` route, and a capture with `-capture-caller-module=<subject>` writes that file alone.
  Where a package of tests has `module_<subject>.go` or `module_<subject>_test.go` files, the route's rows in that package's lists stand in the file of its subject, and the rows of its request types in `testdata/issue_key_census/<subject>.txt`.
  A small case table of one test keeps the rows of every subject.
  A subject is not a route module, which is `api` or `v1legacy` alone.
  To find it, search the `module_` files for the longest part of the new route's path that they hold: a `/api/v2/broadcasts` route is one of `posts`.
  Where the files of several subjects hold it, as they do for `/api/v2/issues/{key}/`, choose the subject of what the route reads or writes.
  `internal/dispatch/api/testdata/v1-routes/` holds one empty file for each `/api/v1` route that is left, and a test refuses any other, so that list only gets shorter.
  The file of a route that goes moves to `testdata/v1-ended/`.

- `internal/dispatch/routes/v2/going/` holds one file for each route of `/api/v2` that is on its way out.
  Its one line says what takes the route's place: one or more routes of `/api/v2`, each with the query that it needs, or `for programs:` and a route below `/api/internal`, or `none`.
  The folder gets emptier until the last of these routes is gone, and a new route needs no file there.
  The file of a route that goes moves to `ended/` beside it, and the route then answers `410 API_ROUTE_ENDED`, which names what took its place, or says that nothing did where the line is `none`.
  In `ended/` the line can also name `GET /assets/{chunk}.js.map`, the source map of a script and the only address outside `/api/` that a line can name.
  `internal/dispatch/routes/v2/going-allowed.txt` names each route that has had a file there or in `testdata/v1-routes/`.
  Once such a route is served no more, a test asks for its file in `ended/` or `testdata/v1-ended/`.
  Without it, the callers of a route of `/api/v2` would get a bare `404`; the file of a route of `/api/v1` changes no answer, and only keeps the route from coming back unseen.
  A test also refuses a route that is served and has a file in one of these two, and a new route of `/api/v1`, which is ending.
  A route that goes leaves its line in that list.
  A route that is to stay after all leaves the list with its file.
  A case that many `/api/v2` routes meet, such as a question that is missing, has one condition and one code: `shared` declares the two together in `internal/dispatch/api/apicode`, beside the condition.
  `internal/dispatch/routes/v2/refusalfaults/` holds one file for each old route that answers such a case otherwise, with a line for each of those refusals, and a test refuses any other, so that list only gets shorter.
  `internal/dispatch/api/testdata/v2-refusal-codes-beside.txt` names the codes that stand beside the cases, because a caller does something else next.
  An `/api/v1` address that no route serves answers `410 API_V1_ENDED`.
  The answer names what took the address's place: the route that the file of the same method and path in `ended/` names, or the one in `going/` once that route is served.
  Where that file names `none` or a successor `for programs:`, the answer names the list of the routes alone.
  In every other case it names the same path under `/api/v2` where a route serves it, unless a word stands where the route takes the id of an issue, a project, an artifact, an ask, a comment or a message, and otherwise the list alone.
  It also gives the shell command that installs the newest `dispatch` into a new directory under `/tmp` and leaves the installed plugin as it is, because a session keeps the `dispatch` command it started with long after a deploy.
  For this answer and that of an ended `/api/v2` route, a request that names a page build gets those words in `hint`, and in `error` words for the person at the page, which hold for a page that was open during a deploy and for one that still keeps a write of an earlier build after a reload.

- One thing has one record, one kind and one command.
  Each table, each kind of node or link and each command states the one thing that it holds or the one job that it does.
  No two state the same, a new one names the one that it replaces or the nearest one and why that one cannot do it, and one that is to go names its end and the issue that deletes it.
  The statement of a table stands in `internal/dispatch/store/table_statements.txt` (`internal/dispatch/store/README.md`, "Rolling releases"), and the statement of a node kind, a node type or a link kind in `internal/dispatch/statements/kinds.txt`.
  Only the statement of a node type also names the kind of its nodes, and the types that the statements give are those of the schema, no more and no fewer.
  A type with another kind, a type in the place of a kind and a kind in the place of a type are refused.
  The statement of a command is the first sentence of its `description` in `packages/contracts/src/dispatch-tools` or `packages/contracts/src/dispatch-route-tools`, and the statement of a command without a declaration stands in `COMMANDS_OUTSIDE_THE_SPECS` (`packages/envoy-client/src/dispatch-command.ts`).
  An entry there has the same parts as a declaration, `nearest`, `replaces` and `until`, and the test of that list holds it to the same rules, because `internal/dispatch/statements` reads only the declarations.
  `dispatch --help` prints both.
  The rules are `internal/dispatch/statements`, which only tests use, so the running server refuses no kind: a kind that one server does not know can come from another one during a release, and a refusal could cost a person a save.
  The tests see each kind that `internal/dispatch/graphstore/kinds.go` declares, the links of the block schema among them, a kind of link in `GraphEdgeKinds` and in the view `graph_edges`, a kind of node in that view and among the types of a migrated database, and every kind that a test leaves in its database.
  Each database that `storetest`, or `isolatedDatabase` of `store`'s tests, makes for a test is read before it is dropped, and one that a test makes by itself is not.
  So a kind of node or link, or a type, that stands in none of these declarations is refused before the merge only if a small test writes it into such a database.
  A new type of block is seen once a migration adds its type of node.

- `/api/internal` holds the calls that only Dispatch's own programs make, such as the Legion daemon, the plugins' `legion` tool and the web page.
  An internal address is a second address of a row (`RouteRow.Internal`), or the only one of a row whose `Versions` is `OnlyInternal`, and never a copy of a row.
  `POST /api/internal/rum/forward` alone is no row: `internal/dispatch/routes/mounted_paths.go` mounts it, as it mounts its public address, since no caller rule of a row answers an agent's token with the forward's `401 NO_IDENTITY`.
  `internal/dispatch/api/internal_mounts.go` states its programs, its callers and its refusals, from which the document describes it.
  The same handler stands at each address, so the caller rule, the sight class, the project, the Legion fence, the request key, the types and the refusals are one.
  A call that takes or refuses more than the public one is a row of its own: the read of one report also takes the receipt `latest`, and answers it with `RUN_HAS_NO_REPORT` where the run has no report.
  The internal address can have another method and other words than the row, and a rule that finds a route by its method or its path asks `ApiRoute.RowAddress`, which is the same at each address.
  One rule compares the public address instead: whoever removed a document gets its kept answer again at `DELETE /api/v2/artifacts/{id}` alone (`ownRemovalFirst`), so that row takes no internal address while the rule stands so.
  The digest of a keyed write covers the public address at both (`ApiRoute.KeyedAddress`), so a write sent again at the row's other address gets its first answer.
  The `Link` to the document stays the one of the address in hand, also on a kept answer.
  The row, or the facts of the mount, name each program that the call is for; the names are shown in the document and give no right.
  The index `GET /api/v2`, the public OpenAPI documents and the going catalogue leave these addresses out, and `GET /api/internal/openapi` describes them alone, each of them: `TestTheInternalCallsStandInTheirOwnDocumentAlone` compares it with every address that is served there.
  They change together with the program that calls them, so they carry no promise to another client.
  A refusal code that only such a call answers is declared with `internalOnly` in `apicode`, and the public documents leave it out too.
  `internal/dispatch/api/testdata/internal-routes/` holds one empty file for each of these addresses (`TestTheInternalCallsAreListed`), so two pull requests that add different calls change different files.
  A call that a person or an agent needs for their work has a public route, and a program that makes the same call uses that route.
  A call that only these programs make gets an address here, also where a public route still answers it.
  The server does not start with a row whose internal address names no program, or has other path values than the row.
  That a mount names a program is held by `TestTheInternalCallsStandInTheirOwnDocumentAlone` alone.

- A Legion worker reads its task with `GET /api/internal/agents/{session_id}/task`, which needs no issue and no launch: the proven session is the whole question, and only that session may ask it.
  A session can have several open launches, and the order in which it gets them is fixed: first the one whose text it has read and not reported, the earliest read first, then the one whose text was saved first.
  So a read that is sent again after a lost answer gives the same launch.
  A launch that is not ready, because its text or an input is missing, holds no other one back, and neither does a newer launch that was taken from the session.
  The worker names in `reported` each launch whose report it has made and Dispatch does not have yet, so that it gets the next one.
  A session with no open launch, or with none that is ready, gets `404 NO_TASK_READY`.
  `409 TASK_LAUNCH_TAKEN` names the newest launch when that launch was taken from the session and no other is open.

- One list, `store.RowSecurityClasses` (`internal/dispatch/store/row_security_classes.go`), says of every table, partition and view of Dispatch whose rows it holds, and which row gives each of its rows a project or an owner.
  The triggers that stamp a row with these keys and pass its changed keys to the rows below it are made from that list, so a table states where its project comes from once.
  A migration that makes a relation adds its entry, and `TestEveryTableIsClassedForRowSecurity` fails on a relation of the migrated catalog that has none.
  A row that an earlier build wrote has no keys until its next change or until the key fill reaches it, and no read depends on them.
  A block of a document and a block's text wait for the fill alone while the fill of their table has not begun, because one write changes many of them (`UpdatesLeaveUnfilled`).
  A batch of the fill has half of PostgreSQL's `deadlock_timeout` to end, so a request that waits for one goes on before the server looks for a deadlock.
  One row of `search_items` alone may take 5 seconds, because its text can be too long for that (`FillRowLimit`).
  So a row's first keys must not carry many others along: they pass to no table whose own fill has not begun, and to no row of their own table that has none yet.
  Within a table the fill carries the keys on itself, in bounded pages, and `TestNoRowOfTheKeyFillCarriesManyOthers` holds every other link of the class list to one row.
  Before its first block, the fill of a table commits a mark, `key_fills.started_at`, and then waits until every transaction that could have missed the mark has ended, so a trigger that reads no mark may leave the rows of that table to its fill.
  It then waits once more, for the transactions that had begun to write by the end of the first wait: one of them can have read a source whose first keys were not committed yet, and stored a row without keys.
  Each transaction of the fill checks before its commit that it changed nothing but keys, and one that did stops the whole fill (`key_fill_guard.go`).
  The fill also stops itself before a batch while a server runs that does not record each session's use, because such a server stores an agent's words behind it without the agent's project.
  The server runs the fill under an operator's pause and at a pace; `store.FillKeys`, which only tests call, has neither.
  A row takes its keys from a parent that stands already, and a later change of the parent's keys reaches the row.
  A row that copies words keeps their keys as of the copy (`RowSecurityParent.Copy`).
  A row that names a parent that nobody stores is saved, and it is closed until a write of it finds the parent (`RowSecurityParent.Required`).
  The store's lock order writes an item's graph node before the item, so the item's insert passes its keys to that node (`RowSecurityParent.Late`).
  Several rows of one table are locked in one order on every path.
  A propagation follows the registry's `KeyOrder` where the rows pass keys on, or where a statement of the server locks several of them (`OrdersRestamp`).
  So such a statement takes its rows in that order too; a store test lists the orders of today's statements, and no check reads a new one.

- A row that an agent session writes takes its project from that session's row in `agent_sessions`, so a request records the session's use before it writes anything.
  It records the use where it is charged for its database time, once it goes on as that session or through it (`WriteAsSession` and `ActThroughSession`, `internal/dispatch/api/core/session_use.go`), so one place names the session for both.
  A session that its own token proves is recorded earlier, when the token is checked.
  A check that can still discard the session records nothing (`ResolveBearerSession`).
  A daemon's write with a borrowed token records it later, after the fence's first check.
  A read at a past time records the use too, because the agent gets what its credential may see now.
  A direct conversation that is read as a session records the use before the request answers anything, once the session is known to belong to it.
  A personal token that reads an agent's answers, or a conversation with `?session=`, records the use unless the agent is known to act for another person or is a Legion daemon (`ReadThroughSession`, `internal/dispatch/api/core/session_use.go`), whether or not the agent is in the conversation.
  A person's look at a colleague's agent is no use of it, and the token's projects would hide the agent from everybody who does not see them.
  A browser records nothing, because its person looks at agents and does not go on as one.
  The empty list of answers that a hidden agent gives records nothing either, and neither does a read of the answers that is refused for its query.
  The answers record the use before they read the list, so that the list is judged with the record and its cursor passes over nothing that waited for one.
  Only the read itself finds out that a cursor is stale, so that refusal leaves the record.
  While row security is off and nobody is limited, a request whose session's use is not recorded within 200 ms of waiting for a lock, or within a second in all, goes on without the record, and the session's next use makes it (`recordSessionUse`).
  What that request writes can keep the session alone as its owner, so each case is a warning with its reason (lock, time or error) and the count of such cases with that reason since the server started.
  Once row security is on or a person is limited, such a request is refused instead, unless a second try within the server's transaction bound records the use.
  It is refused too, after the same second try, while the token lists a project that is not public and the session's record lacks that project, because the record alone places an agent in a project, and without it the agent shows to a reader who may not see that project (`access.SessionUseRequired`).
  Where the token is held to that one project, the record also has to place the session in a project (`agent_sessions.project_key`), because the row policies read that project to place the agent that an event names (`ownerNamesAgentSQL`, `internal/dispatch/store/row_security_named_agent.go`).
  It is refused too where an agent of which Dispatch has no record reads its own answers with a personal token while a project is private: the record decides whether the agent finds its direct messages, and the cursor of a list that left one out would pass over it.
  The error says that a retry helps, and a later read with the same cursor, once the session's use can be recorded, gives the messages.
  Every other request goes on beside a private project, so a record that cannot be written holds up no agent of another project.
  Where the project's Legion fence holds up the record, the request does not go on without it: it waits within its transaction bound, because its own write needs the same gate.

- Before the secrets broker hands out a login that names projects, it has Dispatch record the login in the session's row of `agent_sessions` (`RecordIssuedLogin`, at `POST /api/internal/access/logins`).
  Dispatch hides an agent by the projects that its row names, so the row has to name them before the agent can get or send a message.
  The record is what the first request under the login stores, so that request finds it written, and it records the login itself where the broker could not.
  It also ties the session to the login's person (`session_owners`), so that nobody else's token can name the agent before the agent's first request.
  A session that is another person's stays theirs until that request, which asks the broker who holds the session's name.

- While a project is private, a full member who may not see it finds each agent that Dispatch has a record of, and reads its conversation, unless a record names a project that the member does not see.
  `session_clause_visible` holds that rule for one agent and `access.RosterSessionsSQL` for a list of them, and `TestRosterSessionsMatchTheScalarVisibilityRule` holds the two equal.
  A row in `agent_sessions` alone is no such record, because a migration gave one to each agent that the listener listed, also to one that never used Dispatch.
  `dispatch_session_recorded` tells such a row from one that a use, an entry of the agent or a person tied to it stands behind.
  The records that hide an agent are the projects that it wrote in or reached, and those in its row of `agent_sessions`: the project that it belongs to, and each project that a credential of it listed.
  A project that the credential has lost stays in that list, because the agent can hold what it read there; it only hides the agent, and gives it no project.
  What the person who started the agent sees does not count: one person's login can run agents of many projects, and a full member's credential reaches a private project only when its list names it.
  That list is recorded before the handler reads anything, and a use that cannot be recorded is refused while the record lacks a listed project that is not public (`access.SessionUseRequired`).
  For a daemon's write with a borrowed token, the layers outside the fence read before that record, and what they answer goes to the daemon.
  A personal token that names a private project and reads without naming the agent that it serves marks no agent.
  An id longer than `store.MaxSessionIDBytes` stays hidden, because it has no row that could name what it used.
  A limited member reads the whole conversation with an agent whose only login is theirs, as long as the agent's row in `agent_sessions` names them and no project that they do not see (`session_content_visible`).
  A token that Dispatch made only names its agent, so that row alone opens nothing.
  A credential without a list leaves no project in the row, so when a limited member loses a project, each agent tied to them keeps it as reached; an agent tied to a full member keeps it only where its row names it (`accessrule.RecordReachedProjects`).
  A person's own pod that no record names yet is shown to a full member only at their own sign-in, because a token is held to its list, and nothing says yet which project the pod works for.

- A stamp locks its parent-key sources before a separate read, so a wait for a change of keys cannot retain the snapshot from before that change.
  An unlocked parent-key read relies on the source's change to stamp the row again, and the generator refuses such a source whose keys can change where nothing does that.
  The separate claimant check (`unnamedHolder`) closes an issue source while a session holds its issue and no agent source was stored.
  A stamp reads a source only for a row that names one, because PostgreSQL would otherwise plan the read of a null again for each row.
  The conditions that a propagation adds so that an index finds its rows (`lookupHints`) follow from the edge's own condition, or a row would keep its old keys.

- A named invocation binds one authenticated key owner's opaque id to a digest and a generation in Postgres.
  Its logical step keys address generation-scoped rows in the existing keyed-write engine, never the owner's plain-key rows.
  The invocation's shared logical expiry makes those rows unreachable together, while each physical row retains its own lifetime so an admitted late handler and its owed delivery can finish.
  The invocation read is a read-only projection: it claims and resumes nothing and exposes no stored answer.
  A step that changes something outside Dispatch's database stores a recovery point before it calls out, because no transaction of ours can say afterwards whether the change landed.
  A stored success removes the point, and a stored refusal removes it only where the same attempt stored it and knows that it changed nothing outside.
  So a point that is left means that an attempt may have landed: a step with no stored answer asks again when it is repeated, and a step with a stored refusal repeats that refusal.
  A Stop whose session already answered is the exception: its point then holds that answer, and its repeat asks nothing outside.

- An issue-state PUT prepares the complete status plan, pending documents, decision withdrawals, comments and optional reason before applying the plan in one joined ledger transaction.
  The completed recovery point commits with those writes, so a retry returns the final answer without repeating the status or reason.
  Other writes of an issue tree wait for a close in it, so a close reads its checks before it locks the trees, and judges a refusal again under those locks.
  It reads the proven-sessions setting of each project it writes under that setting's shared lock, before any other lock as a PATCH does, so a change of the setting waits for the write and one value judges the whole plan.
  Legacy status-change and PATCH callers retain their own transaction boundaries.
  A reason belongs to the issue it was given on: the event of each other issue that the write moves names that issue in `cause`, and a reader who may not see it gets neither.
  An event with no reason names none, because the event store's public view leaves out each event whose cause is a status write on a private issue.
  The view decides by the cause and not by the reason, since the outbox sends a copy without a long reason when an event is too large.
  Each path that knows its reader applies that rule.
  The API's event lists and its live socket, the listener and `envoy-dispatch issue-records` take `contracts.DispatchEventProjection`, `issue-records` takes `contracts.DispatchEventRelationships` for the event of a check result, and both redactors apply it in one function (`redactDispatchIssueEvent`).
  Neither reaches the event store's public view, which applies the rule in its own SQL.
  The message on an issue's own subject has neither where the cause is an issue of a private project other than its own (`core.Server.OwnSubjectEvents`), so a session that may see both issues reads the reason in Dispatch.

- Invocation advertising is deployment configuration, not a handler feature gate.
  Static OpenAPI declares false; the served document takes the setting before encoding and validator generation.
  The deployment enables it only after every serving replica handles invocations.

- A write route that declares `HidesRow`, each one a change of a comment, a message, an ask or a check result, answers a row its caller may not read as it answers an id no row holds, and a token held to one project with that project's refusal.
  The gates before the handler and the kept answer of an `Idempotency-Key` read that declaration.
  A repeat reads its caller's access again before it shows a kept answer, because the access the gates read can end before the key's answer is read.
  A route that declares none, such as a reply, a delivery or a follower, is not held to this rule.
  The check-in parts of `PATCH /api/v2/issues/{key}` declare none and keep the rule themselves: in the write, and again before a kept answer, they answer an issue that the caller may not read as an issue that does not exist.
  The handler asks for itself whether its caller reads the row (`RequireCallerReads`), before any rule about what the row holds, because the gates let some callers past a row they may not read.

- One address of `/api/v2` may answer for several kinds of a thing: its row states `Cases` in place of a handler, and each case is an entry, a whole row with the caller's rule, the sight, the limit of a body and the kept answers of that kind (`internal/dispatch/api/core/route_cases.go`).
  A right stands on the entry and never beside `Cases`, so no kind takes the rule of another.
  An entry keeps the name that its own address has or had, so an `Idempotency-Key` and the check for hidden things know a write by one name at both addresses, and the server does not start while two rows of one name differ in a rule.
  Of a rule that is a function, it compares only whether both rows state one.
  The switch asks the gates of the cases before it looks anything up or reads the body.
  Where the choice of the case looks a thing up, it sees what the caller sees, and for a write by a results token or a delegated one the project of that token alone.
  A delegated token keeps the caller's view where a case that the request can reach states `DelegationRead`.
  A limited token that only some cases admit gets one refusal for each thing that is not for it, whether the thing is missing, hidden or of another kind.
  The limits are those of `RefuseLimitedToken`: a caller whom another rule refuses gets the refusal of that rule once the case is known.

- Dispatch judges the answer and the reason of a check's `pass_stands` on every result, for every reader, and takes the roles, the results and the commit that it names from the results the reader is shown.
  So a yes can come with no result named.

- A token that names a private project reaches it only when the person it acts for sees the project: Dispatch judges each write by what that person sees.
  Two tokens act for the project they name, whoever their entry's person is.
  A Legion daemon's own token sees its project in every read and every write, and no other private project (`DaemonProject`, `internal/dispatch/access/credential.go`).
  A route that refuses a restricted member refuses the daemon whose entry names that member too.
  The caller that Dispatch keeps of its request, as in a search's record, is the daemon's session and not that person (`noteBrokerCaller`, `internal/dispatch/api/core/sightkit/broker_token.go`).
  A CI run's results token writes its results there (`HoldListed`, `internal/dispatch/api/core/sightkit/sight.go`).
  A token of no person sees the private projects it lists.

- Remove a route only when nothing calls it, in the code and in what runs.
  In the code, no program on the default branch of this repository, or of another repository of this project, calls it.
  The same pull request may move the web app off it.
  This search is also the proof for the calls that the server makes inside itself, because the access log does not show all of them.
  In what runs, no copy makes the call, and nothing starts or wakes a copy that does, such as a pinned image or the image of a stopped session.
  Production's access log of the last 24 hours names the programs to check.
  A person's own computer or Sandbox, an open page and a call that somebody types hold no route: each gets the `410`, which says what to do instead.
  The route's file then moves from `internal/dispatch/routes/v2/going/` to `ended/` beside it, where each route that its line names must be served already, or from `testdata/v1-routes/` to `testdata/v1-ended/`, where it stays empty.

- Expand a schema in one release and contract it in a later one, once no running build uses the old shape (see the [store's rolling release guidance](internal/dispatch/store/README.md#rolling-releases)).

- The first completed search-upkeep activation leaves a permanent database record (`search_upkeep_switched`), because clearing temporary activation state for a restored corpus cannot make the older embedding and coverage shape current again.
  The activation writes its record in the same transaction, and no reset removes it.
  Until the record exists, the older trigger functions maintain the older embedding shape and coverage counts; once it exists they return without that work, so a trigger's presence does not show which shape is current.
  Restore tooling must preserve queued text and the record, from one consistent source state, before a schema begins recording activation.
  The window writer is repaired in a separate deployment before the migration that replaces the compatibility probe, because an invocation already open can retain the preceding function body.
  An image rollback keeps the newer schema, so the older release must read queued window text and restore current text and covers before it settles a vector.
  Before the switch, the server's fold and coverage read use objects of the older upkeep.
  Each of their transactions first takes the record's table in `row share` mode (`HoldKeptTriggers` and `HoldUpkeepSwitch` in `internal/dispatch/upkeep/gate.go`), so a removal of those objects that takes it in `exclusive` mode waits for that work.

- The holder of the search upkeep and that of the embedding queue ask once a second whether they may run, and not before each batch, because a batch can come many times a second and the answer seldom changes.
  Each write still proves the hold and the marking state in its own transaction, so an answer that no longer holds can cost a look or a model call, but never a write.

- The store removes the older search upkeep in the background after the server serves, and in no migration, because the drop of a trigger or a column waits for every open write of its table (`internal/dispatch/store/README.md`, "Removing the older search upkeep").
  It starts only while search upkeep is active on a database that has switched, and it does not check which builds run: the deployment must first retire every release that uses the older objects without a hold on `search_upkeep_switched`.
  Until a database has switched, the coverage route still answers from the older counts, so the release adds no wait before it serves.

- The block-index worker repairs inherited window membership once, after those earlier transactions end.
  Its list of owed owners is separate from the ordinary window marker, which an earlier writer can clear beside stale windows.
  One function chooses the text and the blocks of a document's windows for the repair and for the ordinary window pass (`windowText` in `internal/dispatch/docs/window_source.go`), and the two differ in what they do where a block is missing.
  Over a live block that has no ID yet, the repair waits for the settlement that gives the ID or, with none pending, takes the ID from the index, and refuses the document where the index lacks it; the window pass writes the windows without that block, or, while an open room answers for the document, leaves its windows and its marker to a later round.
  Where the document's own content does not give every block, for example because it does not decode or parse, the window pass writes windows without the missing blocks and their text, and the repair keeps the earlier windows.
  Such an owner stays listed with its reason, as does a document that ordinary indexing refuses, and completion does not wait for it.
  Everything from outside the document, such as a lock, a database error or a pending settlement, is tried again and holds completion back.

- A block can get its ID, or another one, while its document's text stays the same, and then no new version has the windows written again.
  So a settlement and a rebuild each mark the document's windows as owed where they end without a new version, in the function that then refreshes its anchors (`endWithoutVersion` in `internal/dispatch/docs/anchor_refresh.go`).
  A full document, whose settlement is refused and comes again every ten minutes (`fullDocumentResumeWait`), is marked by each of them.
  A window pass whose document was replaced between its read and its lock writes nothing and leaves the document owed, because it would clear the mark of a write that it did not read.
  A pass whose read is ahead of the latest version is the exception: it writes the windows of that version and clears the mark, because typing would otherwise hold them back for as long as it goes on.
  The settlement after the typing puts them right, because it writes a new version or marks the document again.
  In a full document whose text is ahead, no version can be written, so its windows keep the block IDs of the latest version until it has room.

- An issue that a PATCH names and its first read does not find stays missing for that attempt of the request, whoever creates the issue in between.
  A new attempt, after a conflict in the database, reads again and can find it.

- Dispatch resolves any listener data a write needs before opening the write transaction (`ResolveThenLock` in `internal/dispatch/api/core/sightkit/envoy_resolve.go`).
  A transaction appending events for several owners takes all their locks with `store.LockOwners` or `events.Broker.LockOwners` before it changes or locks a row, so concurrent writers take locks in the same order and no other write waits for a row behind a busy owner.
  A command plan and its approval resolve claim holders outside their transactions and check that the holders still match when they build the plan again.
  A plan's grant check measures a membership confirmation's age at the read, not at the transaction's start, so a wait cannot keep an expired confirmation valid.
  The records of a deploy, of a merge bot group and of a changed stack lending take the lock of each project that names the repository before they change or lock a row (`events.Broker.LockRepositoryProjects`).
  A plan that names a merged pull request also locks each issue that waits for an issue whose own pull request merged through that one, and answers `409` when after its locks it has to tell an issue that it did not lock.
  Once a write is stored, the questions to Envoy that name its recipients in the answer share one deadline of one second, which begins at the first of them; the database reads between them keep the request's context.

- The run of an approved row of a command plan resolves claim holders outside its transactions, as the plan and its approval do, and checks that the holders still match when it reads the plan again.
  The route that writes an approved claim uses the same answer and does not ask again whether the holder still works (`issuekit.WithHeldJudgement`).
  The transaction that orders a run's approved rows (`serializeGoingWrites` in `internal/dispatch/api/going/going_plan_caller.go`) holds the run's own advisory lock and a connection and writes nothing; it stays open while the route of a row runs, also while a close reads GitHub and while the questions to Envoy name a stored write's recipients, and an undo of the same run waits for it.

- The merge window reads a legacy CI settlement's completion times only for an open pull request at its recorded head, before the write transaction.
  The transaction checks eligibility and the CI serving mode again.
  If it needs completion times that the earlier check left unread, the delivery returns to NATS without committing its window writes.
  A settlement that creates the pull request's first window-facts row commits that unread row without journalling or handing the delivery back.

- Build announcements publish under a session advisory lock that excludes the announcing transactions of every process.
  The publisher holds no transaction during a bus call and marks each acknowledgement on the connection that holds that lock.
  A publish pass ends at the first failure so announcements reach the stream in their order.
  A process that freezes while publishing keeps the session lock until its connection ends; the idle-transaction limit does not release it.

- A route that no limited member needs, because neither the web page nor the `dispatch` command calls it, sets `FullMembersOnly` beside its sight class (`internal/dispatch/platform/routing/policy.go`).
  A limited member, also with a personal token, gets `403 RESTRICTED_MEMBER` there before any layer reads a row, so the answer is the same whether or not the row exists (`HoldToFullMembers`, `internal/dispatch/api/access/sight.go`).
  A caller rule that is judged early (`GateCallerRule`), as the one for a Legion daemon is, stands before it, so a limited member whom it refuses gets that rule's refusal.
  A caller rule that is judged late (`GateCallerRuleLate`) stands behind it, so there they get `RESTRICTED_MEMBER`, also where the rule admits no person.
  Everyone else meets the route's own class.
  Before the page or the command calls such a route, it loses the mark and answers a limited member with what they may see.

- A route that returns a credential declares `AnswerHoldsSecret` (`internal/dispatch/platform/routing/policy.go`), so the keyed-write layer keeps the credential out of the cached answer (`internal/dispatch/api/usecases/request_keys.go`).

- A keyed Stop saves the session's reported withdrawals and the press time on its key before it writes the withdrawal rows, so that a retry can finish those writes without asking the session to stop again.
  The save is best effort: where it fails, the Stop still writes the rows and answers, and a retry after a lost answer gets the refusal of a committed key, or asks the session again where the rows did not commit.
  An answer that comes after the Stop's own deadline is recorded, and nothing of it is saved on the key.
  Recovery keeps only valid, distinct message IDs in their reported order, and whoever pressed Stop first.
  To a retry, a message that was withdrawn at or after the press is done, so it withdraws no other attempt of it.
  A first press withdraws the latest attempt that existed at the press, also while another Stop withdraws an earlier one.

- Package `api`'s refusals write through `internal/dispatch/apirefusal`: as an RFC 9457 problem on every row of `/api/v2`, and as `{code, error}` on `/api/v1` and on the test hooks (`ApiRoute.RefusalFormForAPI`).
  The router's refusals that write through `apirefusal` follow the version of the path.
  Two checks hold every row of `/api/v2`: the route's refusal policy holds each code to the codes that the row declares, and the test binary holds each refusal body to the row's operation in its committed document.
  The second check reads an answer with a status of 400 or more, and a problem at any status.
  A test hook declares no codes, so the policy reads none of its answers, and its bodies are held to the hooks' own document.
  It lists a route that no document has, such as one that a test makes up, and does not hold its refusals.

- A `/api/v2` row answers a past time only where its own read class says so (`core.AnswersAtACut`), since a handler that reads the present for one part would show present data as past data.
  Its handler reads every part at the cut that the request's context carries (`asof.CutFrom`), except a part that the route's own text gives as a present value, through readers that answer at a cut whether or not the `/api/v1` route calls them there.
  The two issue lists send a statement of their own (`internal/dispatch/api/issues/lists/issue_list_v2_as_of.go`), because the statement of the present list reads tables that keep no past form.
  `workflow_nodes` and `workflow_tuples` hold no row at a past time, except for a read whose cut asks for them with `WithWorkflowRecords` (`internal/dispatch/asof/shadows_workflow.go`): that read builds each node from the values that its tuples recorded by then.
  Each handler names each member that the records of that time do not give by its place in the `/api/v2` answer.
  The row declares those places in `AbsentFields`, and the `/api/v2` document then requires none of these members in any answer that holds them, except a member whose field says in `StillRequired` which client needs it.
  The document states one requirement for each schema, so where two rows answer the same schema, each of them marks the member.
  A form of the read that the row does not answer at a past time, a parameter or one value of it, is refused `400 AS_OF_NOT_SERVED`.

- Each route of the table and each socket declares who may call it, its caller rule, and the router refuses a caller the rule does not admit before the handler runs (`internal/dispatch/api/usecases/route_callers.go`).
  The server refuses to start with a route or a socket that declares none, so a new route cannot leave it out.
  `GET /assets/{chunk}.js.map` (`platform.SourceMapRoute`) stands outside the table, behind the same layers and the same start checks.
  Every layer and handler behind the gate reads the caller the gate admitted and resolves only what that caller does not carry.
  A write after its late body, GitHub read, archive check or wait for a lock resolves the credential again only to stop once it has ended, and takes no caller from that answer.
  The refusal of an ended credential then says nothing about the caller that the request was admitted as (`core.ForgetEndedCaller`): it is what the credential's next request gets.
  An outage ends no credential, so its refusal keeps what it says about that caller.
  The same holds for a run report or launch after its GitHub waits (`RecheckBrokerWriter`), and for an open socket or event stream.
  A launch asks this before its transaction opens; the question before its commit is a separate one.
  A socket or an event stream also stops once the broker's answer gives its token other rights than it was admitted with.

- Before a request's first storing write takes a connection, one shared check resolves its credential again if the last resolution was more than one second ago.
  This check runs outside the transaction, leaves fast requests without another identity read, and excludes background work, an architecture import that callers can share, and an approved command-bar change.
  Its credential resolution contributes to the request's one authentication-time observation; the preceding wait does not.
  A write that takes its turn (`Pool.BeginInTurn`) runs the check once, before it waits: the check can ask the broker, and a write whose turn is up holds up each later write of its issue.
  Only a transaction that commits a write completes this check for the request; a rollback or failed commit leaves it due after another wait.
  Each further run of a write after a conflict is held to the same second.
  The same check asks once more just before the write commits, because a write can wait after it: in memory for its turn, or for a lock with its transaction already open (`store.WithBeforeWrite`, `going.CredentialStandsOn`).
  A transaction whose record holds no write, such as one of a request's own books, is not asked again there.
  It asks only when the last answer is more than four seconds old, or one second for a broker token.
  An answer is as old as its question: a request can wait between the two, and the credential can end meanwhile.
  A process can use an identity (`identity.IdentityCacheTTL`) and a broker's answer (`oauthwire.MaxValidFor`) for a time after the credential ended, and each of those times with its age here stays below the ten seconds that a revocation has.
  This question reads the database on the write's own connection: a second one, taken while the first is held, could wait on a pool that such writes fill.
  A question that leaves the process, to the secrets broker or for an issuer's keys, gets one second, since the write holds its locks meanwhile, and no answer is an outage that stores nothing.
  An end that the write's own transaction stored does not refuse it, so a personal token can revoke itself.
  Each change that a request makes is stored in a transaction of the pool for this reason: nothing checks a statement that the pool commits by itself.
  The completion of a GitHub account link is mounted beside the API's routes, so it installs the check before its commit itself (`api.Background.AskAtCommit`); the ages above hold there too.
  A side record that commits before a wait must leave out the request's credential and commit callbacks, or it spends that check and can retain the key of a write that stores nothing.
  The recovery point that a step of a named invocation stores is a record of the step's key, as the claim is, so it does not complete the check.
  The point stored before a change outside the database takes the check at its begin all the same, because that change follows it.

- A v1 agent upload establishes its body's actor before a key can release a kept or recovered success; unrelated form errors do not replace independently established admission.
  An ordinary parser failure keeps the keyed layer's claim, failure storage and replay rules, but never grants actor admission or executes an upload.
  Ordinary and discarded inspection share complete request Content-Type, ordinary multipart byte and count eligibility, typed JSON and storable-text validity before establishing an actor, so a key's state cannot change that validity boundary.
  The keyed layer owns original-byte hashing, bounded reads and the decision never to execute a repeat already observed in flight.
  Such a repeat discards file payloads through a private Go-derived multipart reader paired with one metadata-only standard count parser, retaining or spooling no file payload; ordinary uploads retain the standard parser and its temporary-file lifecycle.

- Every mount shares one platform-owned HTTP answer boundary (`internal/dispatch/httpanswer`), outside route middleware.
  Handlers declare an answer's kind before its header reaches net/http, because one route can return a download or a whole answer.
  The boundary alone owns HTTP write deadlines, transport commitment, final flush observation and handler-goroutine recovery.
  It only sets deadlines, all through one function and only until a hijack, and clears or lifts none: net/http clears the write deadline after each answer, the read deadline at the body's end and at the next request, and both at a hijack, while it does socket I/O at moments the boundary never sees.
  A header held by compression or conditional-read middleware is not yet committed.
  The boundary holds a whole answer's header and its first bytes until they outgrow net/http's buffer before chunking, or its handler flushes or returns, so an answer that ends within them gets the Content-Length net/http would give it.

- Every answer is whole until its handler declares another kind, including JSON, errors, dashboard files, `/healthz` and `/metrics`.
  Each kind has its own write budget, so a slow client cannot hold a connection, or the HTTP drain, past the budget of what it reads.
  A whole answer's budget starts at header commitment, not request receipt, so the time a handler spends before its header does not count.
  A download's budget is for each write and each flush, with no total duration bound.
  A download is copied through a buffer, so each write's budget, and the read deadline its commitment sets, start after its source read, and only a write or flush to the client counts as a cut.
  Every `text/event-stream` answer, the going-request, going-run and model-draft streams, is an event stream: each frame has one budget, which its writes and its flush share, with no total stream duration bound.
  A pause between two writes of a download, or between two frames of an event stream, cuts nothing, and neither does the read that asks whether an event stream's caller still resolves.
  What net/http sends after the handler of a download or an event stream returns goes out under a deadline that has not passed.
  Each streamed listing, the unpaged issues and a project's artifacts, ends every write at one absolute end, counted from the listing's start.
  It declares that end at its first write, so an error it answers before then is a whole answer.
  An upgrade is a whole answer until its hijack; each socket then bounds its own writes, its 101 among them (below).
  A deadline ends with its answer and does not reach the next request on the connection.
  A write-deadline cut closes the connection, so a blocked answer cannot hold HTTP drain past its own bound.
  An answer to a request whose body has not reached `io.EOF` carries a read deadline from its commitment on, its own due, so net/http's discard and close of the rest of that body end with the answer; a read that timed out is not the body's end.
  A layer beneath the boundary that set an earlier read deadline of its own and has not lifted it keeps it: the API's drain before its answer (`DrainBeforeAnswer`) reads each body within its own 60 s, and never reads again after a read of the body failed.
  An answer that aborts, by a panic or a failed write, sets both deadlines to the moment it aborts, the read deadline only on such a body, since net/http flushes its buffers and reads up to 256 KiB more of the body before it closes the connection.
  No route reads its request body after its header, so that deadline cuts no handler's own read.
  A request with no body gets none, since a passed read deadline on net/http's background read would cancel the request's context.

- The answer boundary also owns the read deadline beside the write deadlines, so one owner holds every bound of an answer.
  It gives a `GET` or `HEAD` a default bound, counted from the moment the boundary receives it, for its answer's header to reach net/http.
  At that bound it ends the request's context with a cause of its own (`accesslog.ErrReadDeadline`), from a timer, so a database call returns at once and nothing races the handler.
  The timer stops when the handler declares a download, an event stream, a streamed listing's end or an upgrade, and when the header reaches net/http, where the bound of the answer's kind takes over; a route's own bound (`httpanswer.DeclareReadBound`) moves it, and a declaration after the deadline passed revives nothing.
  A route whose code bounds a read longer than the default declares its bound right before the read that bound covers, and again before each later read that has a bound of its own, so one read's time takes nothing from the next one's.
  A route whose answers production's access log shows reaching their header after the default declares its bound before its first database read; a bound that is one route's alone is that route's `Deadline` in the route table.
  When the deadline passed before the header, the boundary sends `503 REQUEST_TIMEOUT` in place of whatever the handler answers or declares, since it cannot tell a complete answer from one whose reads the deadline cut; a recovered panic keeps its fixed 500, and an `http.ErrAbortHandler` after the 503 counts as the handler's return.
  The boundary stands outside the layers that put a header on every answer, so its fixed 500 and 503 drop the handler's headers and keep those layers' by name; a layer that adds such a header adds its name to the boundary's list.
  The access log tells this deadline from a client's close by the context's cause, and an error line that a client's close skips is skipped for it too (`accesslog.ClosedByClient`, and `store.EndedByClient` where the code holds no response).

- Recovery before transport commitment discards stale headers, keeping a `Connection: close` that the server or a layer set, and returns the fixed JSON 500.
  The boundary writes that 500 and the read deadline's 503 through `internal/dispatch/apirefusal`, in the form of the request's path, because it stands outside the routes and sees no route's form.
  After commitment or a socket upgrade, recovery closes the connection without sending a second status.
  The answer boundary completes the request's own access-log row after recovery and final flushing, so a cut or a failed final flush shows on that row.
  The row reads one outcome, the highest of those that happened, in this order: a recovered panic's 500, a write-deadline cut, the boundary's abort of a panic after commitment, the read deadline's 503, a client close, a plain abort (`http.ErrAbortHandler` or a failed write).
  `docs/site/src/content/docs/dispatch/server/access-log.md` gives each bound and describes the deadline and panic fields.

- The packages `api`, `api/core`, `api/search/searchkit` and `api/github` start no bare goroutine: each runs on a count the server owns (`duty.Work`), or on a count that a function owns and joins before it returns (a local `duty.Work` or a `duty.Group`) where shutdown waits for that function.
  The server keeps one list of the kinds it counts, which shutdown's one stop, its one join and its silence WARN all read.
  Shutdown stops admission on every kind at once when HTTP has drained or its drain bound has passed, whichever comes first, since a request may start work until then, and one still in flight at that bound is the one being cut.
  A request whose answer promises work it starts after its first commit (a run, a record, an outcome log) reserves that work's place on its count before the commit (`duty.Work.Reserve`): once admission has stopped the reservation is refused and the request fails before it commits anything, and a start on a held reservation is never refused.
  A search that no search route started reserves its record only when it stores it, and drops that record with a WARN once the stop has refused it.
  A display-tree store takes no reservation, and the stop can drop it, since the next read builds the trees again.
  The one join then waits for every kind, and the pools close after it returns.
  Agent subscriptions, counted apart from the event-feed subscriptions, and agent interrupts wait on the agent stream's NATS connection, which nothing in this process can cut, so the join waits for them until the exit deadline and then passes them with one WARN that names each with its count; it waits for every other kind until shutdown itself passes the join (below).
  A socket's handler enters its count before the upgrade and leaves it once its credential checks have ended, because net/http stops tracking a connection at its upgrade, so HTTP's drain does not wait for it.
  Each check of an open socket starts beside its handler's place (`duty.Work.GoHeld`), which the stop does not refuse, so an editor stays open while its document settles and a credential that ends still closes its socket.
  Both sockets bound the write of their 101, which an upgrade makes after net/http's deadlines are gone, by `docs.UpgradeWriteWait`, so a page that stops reading cannot hold its handler, and the join, in that write.
  The exit deadline cancels each shared snippet fetch from its start, also one a request still waits on while HTTP drains, and the join waits for it as for the others; a cancelled fetch releases its cross-process claim on a short bound of its own, and no later read takes its error as an answer.
  Shutdown runs its joins beside its database-silence probe: if the database stops answering first, one WARN names each join that started and has not returned, a held boot repair, fill or intake by its own name, and each kind of the API's work still running with its count.
  The process then exits without closing the pool, and without waiting again for the intakes that shutdown took over.
  One poll after the exit deadline, so that the API's join can pass its agent work first, shutdown passes every join that has not returned: one WARN names the step it waits at, each kind of the API's work still running with its count, and the connections in use.
  A request still in flight then keeps the rest of the stop grace, so a write that waits on a lock commits and answers, and the process exits once the last such request has ended.
  The process then deregisters, unless the database's last probe got no answer, and exits without closing the pool, since that work can still hold a connection.
  Shutdown joins the merge bot before closing the pools.
  Its CI record reads, including a cold reader's bind, end on the caller's context; an abandoned read-only NATS invocation may finish later, but cannot install its reader or run database work.
  No test refuses a bare `go` statement in these packages, so a reviewer checks each new goroutine for its owner.

- Shutdown joins the saves of parked document edits, those that came before one they build on, after the sockets' handlers: a handler does not wait for such a save, and can start one until it ends.

- Each read that decides what a request's caller sees or what its credential covers runs on that request's timer (`internal/dispatch/api/core/sightkit/auth_series.go`), but for the reads that the description of `envoy_dispatch_auth_duration_seconds` in `docs/site/src/content/docs/dispatch/running-dispatch.md` leaves out.
  No other work runs on it.
  Dispatch's limit on that time is judged from the series the timer feeds, `envoy_dispatch_auth_duration_seconds`, so a gate that is not timed, a wait that is, or a request nothing observes makes the judgement false.
  A timer stops before an answer is written, since the answer can wait for the client, and each request is observed once, under the credential the server acted on.
  The packages that `api` imports cannot import it, so the request's context carries the timer to them: `access.Resolve` runs on it, and `access.Span` opens it for a gate in one of them.

- A credential that has ended stops what it opened within ten seconds: a socket, an event stream, and a write whose body is still arriving.
  A request's caller is resolved before its body is read, and no limit is set on how long a client takes to send one, so an answer given once would let a revoked credential write for as long as its holder kept a body open.
  Every write of the route table asks again in the body its handler reads (`internal/dispatch/api/core/requestkit/body_drain.go`), but for a command bar change that its person approved, which carries no credential and whose transaction checks that person's grant.
  A body asks at the bytes that come a second or more after its last question, and a socket's checks run each second beside its frames.
  An event stream sends its header before the first read that a frame comes from, and after that asks, writes and flushes each frame with nothing between, since the credential can end during any wait (`sendFrame`; a draft's stream reads and asks before each of its frames).
  A stream's other work runs beside its questions where it can wait for a lock (`streamDefinition`).
  A new event stream, and a route outside the table that reads a body, has to ask for itself (`CallerStillResolves`, `routes/rum.go`).
  What was admitted whole and in time runs on: a download, a listing from one snapshot, a run already started.

- The bytes of each body longer than 64 KiB that a route table's write brings count toward 256 MiB in each process, from their arrival until its handler returns or the body is refused (`core.LargeBodies`, `internal/dispatch/api/core/requestkit/body_drain.go`), which bounds the memory of request bodies.
  A write whose next bytes would pass that limit is refused without a wait for room.
  The count is of bytes, not of memory: an upload in JSON can be held up to three times while it is decoded.
  Each part of a counted body has one minute to arrive, or a client that stops sending would keep what it sent counted.
  What the server reads only to throw it away does not count: the rest of a body whose answer is ready or that was refused, and the repeat of a keyed write that still runs, where its route reads nothing from it.
  Neither do the frames of the document socket and of a session's listener, which have limits of their own.
  Such a repeat of an agent's upload counts, since the server reads the upload's actor from it, and so does a JSON body that an `/api/v2` route decodes before it looks up the key.
  A decoded body takes more memory than its bytes, so at its end such a body waits for room beside the other large bodies whose handlers run.
  The room is 8 MiB of bodies in each process, in which a form counts as at most 1 MiB, since its files are not decoded.
  The wait comes before the request takes its key, a database connection or a lock, so a body that waits holds up none that has room.
  A change that a person approved in the command bar holds a connection and a lock before its body is read, so it takes no room and never waits.
  After ten seconds the wait ends in a refusal.
  Each of these refusals is 503 `REQUEST_BODIES_BUSY`, and the same request can be sent again.
  A request whose body is refused while it is read stores nothing: the refusal ends its context, which each of its writes uses.
  A client that does not read its answer keeps the room until the write deadline of every answer ends it (`httpanswer.WholeBound`).
  So a handler reads its body to the end before it decodes any of it (`ReadWholeJSON`, `ReadPastForm`, `readUpload`, `ReadBounded`).

- The source issue owns task custody, confirmation, release, reports and failure rounds.
  A write that needs current authority from a different executing issue locks both owners in key order.
  A plan edit that changes the wait graph takes the deployment's dependency lock shared and locks the issue trees that it reads and changes, before it reads the plans or takes the affected issue locks.
  A take binds its saved request and readiness revision to one immutable attempt and that attempt's input edges.
  The first confirmed launch fixes its location and checkout revision, and a worker proves that launch again before receiving work.
  A seal closes a launch number that Dispatch never confirmed, and a sealed number counts as no launch: the launch after it is the first one, or the one right after the last confirmed launch, as if the number had not been used.
  The launch right after a checkout mismatch can take a new place, except on an imported worktree.
  On an imported worktree the one exception is a merger that the import converted from the older workflow: it keeps its place there, but moves to an approved new head, as below.
  The launch right after an ended one takes a new place when the task has an assigned pull request and is a generated merger or a generated retro.
  For a generated merger, Dispatch checks that pull request's GitHub ids and head as at a first launch.
  For a retro, it checks the repository name, the number and the head.
  A retro with an assigned pull request launches, at its first launch or after an ended one, only while that pull request's head holds the approved report or the work it serves is delivered.
  A merger that the import converted from the older workflow takes no new place: the launch right after an ended one, also after a checkout mismatch, keeps the ended launch's workspace and place key, and takes only the pull request's present head.
  It moves to a new head only when that head holds the report of the producer whose result binds the pull request, or is a merge of main that carries that report.
  With no such producer, or with more than one, it moves to no new head, but its first launch and a launch at the head of its latest launch are allowed.
  A merger that a plan names, and not the import, keeps the rules of an ordinary task, whatever its name: Dispatch knows a converted merger by the stored import, or the import continuation, that holds its attempt, or the converted merger's attempt of the same task that its attempt follows (as when the task is opened again, also under a later plan version), not by its id.
  At the imported launch's revision the daemon opens the imported worktree again.
  At any other head the daemon makes a merger in a worktree a copy of its own, since it opens an imported worktree only at the imported launch's place key and revision.
  The copy's name comes from the place key alone, so a later launch opens the same copy again.
  A merger in the issue's workspace stays in that workspace.
  The executing daemon can save the text of the task with that launch, in the confirmation's transaction and only while its plan and review inputs are the launch's own; a saved text never changes.
  The bound worker reads it, and the recorded time of that first read is no evidence that the worker started.
  A release closes the task before the team inspects its launches and opens it only with the closed task's end proof.

- A merger that the import converted from the older workflow waits for the producer whose result binds its pull request.
  At each of its launches that producer's pass must stand, and no task whose result binds the pull request may be under way again or released with no result: the merge gate sends that producer back to an ordinary new commit, a stale pass offers its task again, a release can leave the producer's fix to the next take, and two writers must not work on one branch.
  While that is not so, the merger's task says that it cannot launch, so the daemon waits for the producer and does not launch the merger again.
  A converted merger holds that producer's work as a generated merger holds the work it merges, as the next item says.
  The next take of the task holds the released fix: the new attempt has its failed check and its findings, the failure names the new attempt, and the new attempt's pass ends the failure round, as for a fix that its team held and then released.
  A converted merger reports the merge commit of its pull request as a generated merger does, and its failing report for a required check that failed, or for a merge conflict at the pull request's current base, returns that producer's work once, as a generated merger's does.
  Every failing report of a converted merger, and of a generated merger launched on a pull request, asks for that return, and a return names the pull request's head and no pull request: Dispatch refuses another shape with `400`.
  When that producer's launch recorded no GitHub ids of the pull request, as the daemon's import writes it, no observation delivers the producer; the merger's report of the merge commit stands when the merged head holds the producer's report, and the producer stays undelivered.
  A converted merger with no such producer has no work to return, and Dispatch refuses its failing report with that reason.
  The import decides an undecided failing report of a live converted merger by the same rule, its shape included: when the rule refuses the return, the import records the failure of the merger's own attempt alone, without the general rule for task reports, and the producer keeps its pass.
  The import asks that rule before it reads the tasks that the report names, so it takes a report that names the merger's own task, or two producers of one pull request, and fails only the merger for it.
  The import turns the older workflow's positional return (`return_to`) of a converted merger into the task it names before it asks the rule: with a required check that failed at the pull request's unchanged head, or a merge conflict at its current base, the producer's work goes back, a failed check also starts its fix, and otherwise only the merger fails; a live report with `return_to` still gets `400`.
  An attempt that follows a converted merger's attempt of the same task, after a return, a retake or a release, is a converted merger too.

- A generated merger holds the work it merges, and a merger that the import converted holds the work of the producer whose result binds its pull request, from the merger's launch until its worker has stopped.
  While the hold lasts, a required check that fails on that work starts no separate fix of it, unless the merger returns the work.
  The hold does not end when a release closes the merger's task, because the release closes the task before it stops the merger's worker, and that worker can still write to the branch.
  A merger's pass does not end the hold while its worker runs either, because a converted merger can pass with no merge commit and still push to the branch.
  A merger with no report holds the work until Dispatch retires its launch, also after a recorded end of the launch, so a failing report that the merger sends before the retirement still returns the work while its task is open.
  After a release closed the merger's task, a report of the merger is historical and returns nothing, and the hold lasts until the retirement or the open of the task with the launch's end proof.
  When the merger's pass stands, or a plan cancelled its task, no report of the merger can return the work, and the recorded end of its launch (its `ended_at` or its scope end) ends the hold too.
  The daemon retires no launch whose report stands, and a plan write does not stop a worker, so for such a merger the recorded end, or the open of its closed task with the launch's end proof, tells Dispatch that the worker stopped.
  A merger that returned the work holds nothing.
  Each write that can end the hold settles the held work once (`SettleHeldCI`), so the failure that the merger held starts its fix at the write that ends the hold: the retirement of the launch, the open of a closed task with its end proof, the record of the launch's end, the merger's own report, a plan write, such as one that cancels or removes the merger, and the reopen of the issue.
  A merger's report reads the hold before the report is recorded, because the report itself can end it.
  That write tells each running task that depends on the work which fix is active, as a failure that starts its fix at once does.
  A required check that failed at the head of a released task's kept result starts one fix of that task too, and the release leaves that fix to the next take: so the failure still starts its fix when the producer's task was released before the hold ended, whichever of the two tasks opens first.
  A required check that fails at the same head before that take goes to the released fix too, and the take holds the fix of each failure.
  A taken fix that passes at the unchanged head is still the failure's fix: the issue's architect hears that it reported no change, and a checker's pass of the work stands, as for a fix that its team held.
  A checker that a release took out of a failure round is replaced there by its task's next attempt, also when that attempt checks the repaired work, so the round ends when that attempt reports.
  A closed issue starts no fix, so a failure that a merger held, or that a required check reported while the issue was closed, starts its fix when the issue, or an ancestor that the write reopens, opens again.

- One rule decides a merger's hold on the work it merges (`HeldWork`), and the workflow read gives its answer on each merger's attempt (`held_work`): the id of the work that the merger holds now, or empty when it holds none.
  For a converted merger that work is the producer whose result binds its pull request, also after a plan stops that producer from merging by itself, since the merger's worker still writes to that branch.
  The daemon holds back its CI notice for a pull request only while `held_work` names work on that pull request, by the pull request that the work's report names, else its latest launch's placement, else its plan binding, and while the merger's launch is live there; work that names no pull request holds back nothing.
  From an older Dispatch that sends no `held_work`, the daemon holds as before: while the merger's current attempt has no report and its launch is live on the pull request.

- A write of the wait graph (a parent, a blocker, a plan's needs, a create, a close, a reopen, a priority) locks the issue trees that it reads, shared, and those that it changes, exclusive (`internal/dispatch/treelocks`).
  A tree is a root issue and every issue below it, and its lock is keyed by the root.
  One exception is a new issue with no blocker, which adds to its parent's tree and holds that tree shared: it and a close of the parent still wait for each other, and new issues under one parent do not wait for each other's tree locks.
  The write holds an issue's tree before it reads the issue's parent, children, blockers or plan to decide, also where that read finds nothing, and keeps it until its commit.
  So of two writes that would close a ring together, one waits for the other and then sees what it wrote, and two writes on unrelated trees do not wait for each other's dependency locks.
  The graph itself names the next tree to read, so a write locks what it knows, walks, and starts another round when the walk leaves those trees; after three rounds it answers `503 WRITE_CONFLICT` and has changed nothing.
  It gives the same answer when a check under the locks meets an issue created after them; neither runs the write again, as a deadlock does.
  A create takes these locks in the queue and reads the graph again after each wait, so only its rounds without a wait count.
  A create with no parent and no blocker takes none of them, since nothing can name its issue before it commits.
  Every such write also takes the deployment's dependency lock shared, because an earlier build and the database functions that confirm or fence a rollout take that lock exclusive, and each must wait for the other.

- The issue workflow route reads a single PostgreSQL snapshot of the selected plan, attempts, launches, standing reports, check states and recorded delivery.
  When a check fails, the write records which confirmed checks still owe a report and joins overlapping rounds before returning the named work.
  The snapshot, take and confirmation read only the stored issue facts.

- Before enabling qualified plan references from the daemon, the deployment owner confirms that compatible Dispatch processes are ready and verifies the departure of every incompatible serving process.
  The database records the confirmation while it holds the deployment's dependency lock exclusive, so no plan or relationship write is open at that moment.
  The registration floor survives deletion of the last cross-issue need.
  The [server process guide](../../docs/site/src/content/docs/dispatch/server/processes.md) describes the resulting rollout behavior.

- A Legion launch has one initial report receipt.
  A correction names its returned predecessor and has its own receipt.
  An exact retry returns its original receipt in its current disposition after retirement or expiry of an HTTP request key.
  A proven worker session may submit its bound report while its daemon is unavailable.
  A correctly bound late report from a closed task or retired task launch creates a historical receipt without advancing the plan.
  For a late tester report, Dispatch uses the applicable results at its tested revision once.
  If they are inconclusive, it tells the architect and does not decide the report later.
  A current tester report that names no tested commit, from a launch with no revision, stays in testing, and Dispatch tells the architect once.
  Accepting a report does not certify its work.
  Older daemons and plugins keep using the legacy handoff and step records.

- A task attempt keeps the number of its team issue's last event at its start (`team_seq` in its stored definition).
  A close of that issue as cancelled stops the attempt's launches only where it came after that event.
  For an attempt with no `team_seq`, which an earlier build made, a workflow import stored, or whose team issue was closed at its start, every such close counts, whatever its number.

- `envoybus.RoleService` is Dispatch's client of Envoy's role service, on a NATS connection of its own.
  A process with the `worker` role opens it at `DISPATCH_ROLE_DELIVERY=service`, which is off by default: that role runs the outbox, and every role send leaves from there.
  It takes the `send` and `read` endpoints alone, refuses any other subject before it connects, and reads neither body.
  The role service answers under Dispatch's own reply prefix alone, so the client refuses an empty prefix.
  NATS acknowledges no subscription, so under a refused reply right a request would arrive and its answer never would.
  The client therefore probes the prefix on each new connection before a request goes out, and fails each request while the server refuses the probe.
  It then connects again every 30 seconds, since the server gives a connection its rights at the sign-in.
  It dials another connection where the NATS library closes one for good, which it does on a server error that it does not know.
  It publishes a request at most once: a request whose connection is lost after the publish ends with that loss, and its caller decides whether to ask again.
  It asks its caller's limit right before that publish, so a request that waited for its connection does not leave after the outbox has lost its hold.
  A request that meets a reconnect can still go out before the new connection's probe, and then reads as one that the service can have taken.
  Each error of a request says whether the role service can have taken it (`RoleService.Request`), since a caller decides on a repeat by it.
  NATS refuses a send by its subject and names no request, so a refusal that can be another request's reads as one that the service can have taken.

- `envoybus.DispatchSessions` asks the listeners' endpoints for Dispatch and reads who is present, on a NATS connection of its own.
  A process with the `api` or the `worker` role opens this client and `envoybus.Publisher` at `DISPATCH_SESSION_DELIVERY=envoy`, which is off by default: `api` reads sessions for its pages and sends the first try of a side question, and `worker` sends every message.
  It shares the role client's connection handling, reply probe and request (`internal/bus.EndpointRequester`), so both fail each request while the server refuses the reply prefix.
  Each operation ends at its caller's deadline or after five seconds, whichever comes first, and a read of named sessions has that one limit for all its groups.
  A failed read is an error and never an empty answer, and a resolve that went out without a readable answer says that the endpoint may have acted.
  nats.go holds its connection's lock through a reconnect, so a presence read is bounded from outside the connection.
  A missing right shows only when the read's own time has ended, so the read ends before that limit.
  The auth service gives a connection its rights at the sign-in, so the check at the server's start opens a refused connection again.

- `envoybus.Publisher` stores a message under the id that its caller gives, so the stream keeps one copy of a message that two builds send on a session's old and new subject.
  It writes the origin record of a direct Send only where the acknowledgement is no duplicate, since a duplicate can name a copy that an earlier attempt stored.
  It refuses a copy of Dispatch's that leaves less than 8 KiB of the server's max payload free, as the listener's send route does.
  It learns that limit from its first connection, so a publish waits for the connection before it measures the copy.

- `envoy.Direct` (`internal/dispatch/envoy`) is the `envoy.Directory` that reads sessions, ends follows and sends to one session through `envoybus.DispatchSessions` and `envoybus.Publisher`, where `envoy.Client` uses the listener's routes.
  `TestBothDirectoriesGiveTheSameAnswers` asks a real listener both ways, and its two tables hold each call whose answers differ.
  Besides, `Session` and `SessionsByID` leave out the roles, and `SessionIncludingStopped` leaves out the roles, the directory and where the session runs.
  No caller acts on one of these differences.
  It asks the endpoint, which probes the session, about each single session that its presence does not call live: a listener writes the presence record of each session that registers with it, so with no listener there every session at work would read as unresponsive, and Dispatch takes the claims of a session that is unresponsive for long.
  Its two lists, `Sessions` and `SessionsByID`, take the presence records as they are and do not probe these sessions.
  The endpoint that `Sessions` asks for the roles names every registered session once, and probes each one that has no registration.
  Its answer is one NATS message, so `Sessions` fails as a whole, and says so, past the sessions that fit into 1 MiB.
  `Sessions` asks about a registered session that the records leave out, and fails where that question gets no answer, so that a presence write that failed hides no agent.
  An outage reads as an outage that passes (`ErrUnreachable`), so a delivery tries again, and a refusal of the request does not.

- Dispatch, not the daemon, posts the `merge-window` check; its conflict questions go to `cmd/merge-window`, which has no authentication of its own, so its deployment admits Dispatch's pods alone.

- The merge-window reconcile lease also covers the default-branch metadata refresh, including on deployments with no window repositories.
  The refresh rereads a repository once its last successful answer is an hour old, and records a retry time when GitHub refuses a read or when the write of its answer fails.
  A repository without a recorded GitHub id goes first until it fails, and then the one that has waited longest.
  Where the time of its reads is over, only the first repository gets a retry time, so failing repositories cannot keep the others out.
  Another process's record of the branch ends the wait of a refused read, because the App then sees the repository, and leaves the wait of a failed write.
  The read that a project's setup makes stores no retry time and leaves one that a pass stored, so the next pass tries again a repository that the App did not see yet, unless an earlier refusal still makes it wait.
  GitHub reads finish before Dispatch opens the transaction that stores a default branch and the first batch of its finalized-event corrections.
  The repository lock and correction writes share that transaction's 15-second deadline.
  Only the refresh writes the later batches, each in a transaction of its own, and `repository_default_branches.corrections_after` keeps the place, so a request that changes a branch waits for one batch however many finished pull requests the repository has.
  They need no answer of GitHub and have a time of their own after the reads, so a repository that the App has lost still gets them, and reads that hang do not hold them back.

- Dispatch's hourly leased pass (`internal/dispatch/hnswfreeze`) freezes each HNSW heap before wraparound autovacuum is due, on one counted direct PostgreSQL connection, with `INDEX_CLEANUP OFF`, so ordinary autovacuum keeps index cleanup.
  The partitions of `meaning_vectors` are the exception: after the other freezes, the same pass vacuums each of them, with index cleanup, whose freeze is due or whose dead rows autovacuum leaves for too long.
  All these vacuums share the connection, so they run one after the other.
  Its live proofs (`internal/dispatch/hnswfreeze/freezetest`, `cmd/dispatch-freeze-test`) are app-owned proof support, not server maintenance.

- The meaning graph builds (`store.BuildMeaningVectorIndexes`) are the only index builds that take memory and parallel workers of their own, within a budget that the deployment sets (`DISPATCH_MEANING_GRAPH_BUILD_*`).
  Every other concurrent build keeps the migration runner's serial rule, and `pgmigrate` refuses sized settings on a build that is not HNSW.
  An issue, ask or message graph is partial on its kind, so every other concurrent build in the database would wait for its build before it turns valid.
  So graph builds, the search index build and the owed index build keep out of each other: each graph build's connection holds `store.MeaningGraphBuildsKey` until its backend ends, also where its process has stopped, and the search index build, the owed index build and the index retirement start nothing while that key is held.
  A graph build starts nothing while `store.SearchIndexLockKey`, `store.OwedIndexLockKey` or `store.IndexRetirementLockKey` is held, or while a session that does not hold `store.MeaningGraphBuildsKey` builds a partial or expression index, so two graphs still build side by side.
  A graph pass that meets such a key or build starts no more graphs, lets its running ones end and answers `store.ErrIndexBuildDeferred`, which its loop logs at INFO; where a graph also failed, it answers that failure alone, so no failure is taken for a wait.
  It ends the same way while the owed index build owes an index or a search index is missing: before the pass has built a graph only where that has been so for less than `platform.IndexBuildOverdueAfter`, and after it has built one at any age.
  So those indexes are built between two graphs, and an index that never builds does not stop the graphs.
  It also ends the same way, with `store.ErrIndexBuildGaveWay`, where a migration run cancels one of its builds, or a statement of its own session, that holds a partition the migration waits for.
  A graph build can keep a transaction open for hours, so the reads that wait for the open transactions of all clients, or count them, pass over a session with its name and that key (`store.WritingClientBackend`).
  Those reads are the keyword table's reach, the recipients' catch-up, the keyword fill's load signal and the activation of search upkeep.
  So send nothing on a graph build's connection that writes a row.
  The copy of the work records into the graph (`graphstore.CopyStores`) waits for the open transactions too, and does not pass over such a session: a graph build only delays its proof.

- The search coverage report in the worker's log (`embedqueue.RunReport`) holds sums over all projects and names no item and no project, because the log has more readers than the report.
  Its lines are written for an operator's alert rules, so a change of their words or fields needs the rules changed first.
  The same holds for the lines of the report on the search indexes (`search.RunSearchIndexReport`).

- The listener and Dispatch share `internal/mergestate`, the merge-state reads owed to pull requests with a subscribed session, kept in the `envoy_merge_state` bucket, which has no expiry.
  A push to such a pull request's head or base and a new subscription owe a read.
  The work after the answer uses the index of open pull requests only after the listener has read the whole bucket once and caught up with the stream leader.
  The listener copies the selected pull requests, applied sequence, and count of all watched subjects before asking the leader.
  When the leader confirms the sequence, each stored subject also appears in the watch, and the bucket holds one message per subject, including delete markers.
  Equal counts prove that the watch holds the same subjects, so a push needs one leader reply once the watch has applied the push's own note.
  Where the watch has not applied the note yet, the listener waits for it and asks the leader again.
  A physical purge sends no watch entry and can leave an extra subject in the watch.
  Once a full watch read finishes, it can credit the stream sequence at the start of that read, including a purged tail.
  A purge can leave that sequence beyond the last entry JetStream delivers during the full read.
  A count mismatch starts one key listing at a time, and the listener removes absent subjects only if the stream and watch stayed at the sampled revision.
  If writes interrupt reconciliation, the listener starts a fresh watch.
  The listener scans the repository's records whenever it cannot prove the index current, and rereads each selected record before marking it.
  Each delivery lease holder refreshes subscribed records when its term starts.
  Any pod that accepted a delivery before its merge-state store opened also refreshes those records once after opening, whether active or standby.
  Dispatch's reader reads GitHub through the configured App client, and the listener stores each confirmed conflict once for each head on each subscribed session's own consumer.
  A copy's message id is that of the session's three-token agent subject whichever subject it is stored on, so `ENVOY_GITHUB_MERGE_STATE_FORM`, which moves the copies onto the merge-state form, tells no session twice of one head.
  A copy that the form cannot name leaves the queue with one ERROR line, because no later try can store it and the copies behind it wait for it.
  One Dispatch process reads at a time and paces each installation of the App, so no number of pushes or subscribed pull requests raises its GraphQL queries past a fixed limit; a second reader beside it would double that limit.
  Its hold runs on the shared connection pool, because a pool that stalls may lose the hold: one of the processes then takes it again.

- The listener answers a push to a branch once it has stored one note of that push in the `envoy_merge_state` bucket, so GitHub's answer waits for no list of the bucket, no index and no write to a pull request's record.
  A push that arrives before the pod has opened its merge-state store is answered at once and leaves no note: the pod marks every subscribed pull request once the store is open, and a pod that ends before that leaves the push unmarked.
  The process that answered then marks each open pull request on the branch, whether it holds the delivery lease or not, and takes the note out after the last mark.
  At its stop it works the notes off once more after its web server has closed: a listing then ends after 5 seconds, and the stop waits for this work only within the 10 seconds that it gives its web server and its loops.
  The lease holder's scan works off a note whose process ended before that, so no change may take a note out before each of its pull requests is marked.
  A record that is too large to store counts as marked, with one ERROR line that names it, since no answer could be stored in it either.
  The notes live under 64 fixed keys (`merge_push.00` to `merge_push.63`), each the list of the pushes whose branch falls to it, and no listener removes a key.
  A key for each push would need a purge at its end, and each purge makes the next push list the keys of the bucket.
  A listener overwrites a value under these keys that it cannot read, so a build that changes the form of the notes must use a new key prefix.
  Dispatch and a listener that does not know the notes pass over them.

- Only the triggers that fill them write `artifacts.ref_key` and the `search` columns.

- Row-level security on `issues` is enabled without `FORCE`, with two all-command policies: the role `dispatch_app` reads and writes only projects named by `dispatch_viewer_projects()`, and every other database login keeps its access through `not (select dispatch_request_role())`.
  The events view and the two Legion views of a live socket read content on a server's request pool for a reader who does not see every row.
  What decides about a row, and what all views share, stays with the owner.
  The document socket reads all as the owner, because all sockets of a document share its text.
  A route whose declaration sets `OnRequestPool` reads and writes there for each of its callers.
  Every other statement runs on the system pool as the tables' owner, whom no policy holds, and the server's own access checks decide what an answer shows.
  The two pools divide the shared pool between them (`store.divideShared`).
  Where the database has no role of requests that row security holds, a server starts without a request pool while row security is off and nobody is limited, and refuses to start in every other state (`openRequestStore`, `cmd/dispatch/startup_database.go`).
  `store.OpenRequestPool` opens a pool that runs as `dispatch_app` (`NOBYPASSRLS`, non-owner, `NOLOGIN`) inside transactions carrying their viewer settings, and rejects a role that owns a relation, inherits an owner's privileges or can bypass row security, since non-`FORCE` row security cannot constrain an effective owner (`store/README.md`).
  Each transaction on such a pool asks the database for its role by the step of its build (`public.dispatch_role_for_build`, `buildStep` in `store/viewer.go`).
  While the row security switch is on, or a person is limited, it gets `dispatch_app`.
  Otherwise a build of step 1 gets the tables' owner, and one of step 2 gets `dispatch_open`, which has the rights of `dispatch_app` and from which no policy hides a row (`store/request_role_rights.go`).
  A project can turn private before the switch is on: until then the server's own access checks alone hide it, and they ask `public.dispatch_privacy_active`, which does not follow the switch.
  Every view in schema `public` sets `security_invoker = on`, and every owner-run function pins `search_path = pg_catalog, public, pg_temp` and revokes `EXECUTE` from `PUBLIC`.

- A route moves to the request pool in its own declaration: it sets `OnRequestPool` beside its sight class (`internal/dispatch/platform/routing/policy.go`).
  Its handler asks `StoreOf` for the store of the request's context and so gets the request pool's (`internal/dispatch/api/core/request_store.go`).
  A shared function that the handler calls takes that store from it, or asks `StoreOf` itself.
  A transaction that the handler begins with the server's `Begin` or `BeginWith` is one of that store, unless its context says that the server works for itself (`store.WithSystemWork`).
  So is one that it begins with `BeginInTurn`, `BeginInTurnLoading`, `BeginInTurnAt` or `BeginProjectWrite`.
  `ReadyPool` and `Database` stay on the system pool for every route, so what a handler writes through them passes the row policies by.
  The router has put the caller into that context: the viewer that the server's own checks judge the request by, and the one project that the caller's token writes to, which triggers store as `writer_project`.
  After a wait, `CallerAfterWait` and `ViewerAfterWait` read the viewer again, for the server's own checks and for the policies, so both judge what follows by what the caller sees then.
  The project that the token writes to stays.
  Only the handler moves.
  The layers in front of it, the one that keeps an `Idempotency-Key` among them, and the server's work for no single caller stay on the system pool (`Deps.Store`).
  So do two reads of what the caller may see: the router's before the handler, and `ViewerAfterWait`'s after a wait.
  A handler that reads it in its own transaction (`SnapshotViewerOf`) reads it on that transaction's pool.
  So does the question whether the session that a personal token names belongs to another person (`ActingPersonFrom`), which a handler asks with its caller.
  Its statement asks a function that runs as the tables' owner (`dispatch_session_of_another`), so either pool gives the same answer.
  No access check leaves the server when a route moves, because the policies hold a request only while row security is on or a person is limited, and a project can turn private before that.
  Where a row that the caller may not see decides what the route does, the handler reads that row as the tables' owner, under an owner rule that each calling route declares (`store.AsOwnerIn`): under the policies a hidden row looks like a missing one.
  A route whose sight class answers a limited member has moved, or sets `FullMembersOnly`, or has an empty file in `internal/dispatch/api/testdata/owner-pool-routes/` (`TestEachRouteRunsOnTheRequestPoolOrIsListed`).
  A route that moves loses its file in the same change, and a new route gets none: the test cannot tell a new route from an old one, so a reviewer looks for that.
  Each route that moves brings a test that sends it beside a request pool in each state of row security (`testserver.InEachRowSecurityState`), and then hides the rows that it reads from the role of requests (`storetest.HideFromRequests`), as `TestProjectLabelsAnswerTheSameInEachStateOfRowSecurity` does.
  Without the second part, a statement that still runs as the tables' owner stays unseen.
  Hiding the rows shows nothing for a route that reads only through a function that runs as the tables' owner: there the test requires the role of each of its statements (`storetest.RequestRoles`).
  A route that reads nothing of its own, or reads only under owner rules, has no rows to hide: its test holds it to that with `RequireNoStatement` or `RequireOwnerRules` of the same states.

- The key of a write stays on the system pool: its claim, the renewal of its lease, its kept answer, its release, and the note that a write outside the database begins.
  Only what has to commit with the write is in the handler's own transaction: the mark that the write committed, and the point from which a repeat goes on.
  It runs there as the tables' owner, under `store.OwnerMaintainsRequestKeys`.

- Each table of content has a policy for `dispatch_app` too, rendered from its class in `RowSecurityClasses` (`store/row_security_policies.go`), and every other database login keeps its access, as on `issues`.
  A read-only login is the exception while a project is private: it then reads the rows that quote other items as the evidence of a run only if it may dump the database (`goingEvidenceConditions`).
  A table whose policy admits `dispatch_app` to no row gives that role no right either, so a request that names it fails instead of reading nothing.
  A table that a handler still uses in a request, and that no request may use in the end, says so in its class (`ClosedLater`).
  The row security switch refuses while a request may read or write such a table, or any other whose rows no policy judges (`tablesLeftOpen` in `store/closed_tables.go`).
  PostgreSQL applies the policy of a partitioned table only to a statement that names that table, so each partition carries the same policy from the transaction that makes it.
  Under a policy an index serves a request only for a leakproof comparison.
  Where there is none, a request takes the keys of readable rows from a function that runs as the owner and applies the policy's rule before any limit (the store's README, "The policies and the look-ups").
  No statement of the server calls one yet.

- A route's declaration lists in `OwnerRules` the rules under which a request of it may read or write past row security on such a pool (`store.AsOwner`, `store.AsOwnerIn`, `store.QueueAsOwner`), and any rule that neither it nor `everyRouteOwnerRules` lists, nor `store.OwnerMaintainsRequestKeys` on a route whose method is not GET, is refused at run time.
  Every such route admits `store.OwnerMaintainsRequestKeys` because a write with an `Idempotency-Key` claims, settles and releases its key in `request_keys` and `request_key_steps`, which no request may read or write.
  `everyRouteOwnerRules` holds the rules that any route can need, such as the one under which a text's references are written for a writer who does not see what it cites.
  Complete pull-request attribution reads use `OwnerAttributesPullRequests`; storing a head and its dependent events requires the separate `OwnerStoresPullRequestHeads`.
  A route that checks the credential of a command-bar run declares the rule for it, as the review of a plan does.
  The start of a run has a rule for the two limits on a person's runs, because a policy hides the runs of a project that the person no longer sees, and a limit that misses a run lets one more through.
  Its statement also resolves what the asker sees, so a start about a project or an issue costs a full member none of its own while every project is public.
  Only the check of a call by the run's agent brings that rule itself (`authorizeCallOn` in `internal/dispatch/api/going/going_agent_call.go`), because a row of the run's plan goes through the route of its tool, which does not declare it.

- Each snippet route reads, as the request, whether a project or an issue that its caller sees names the repository, before a rule of its own reaches the cached GitHub files.
  The process that reads GitHub for it first takes a claim, which is a row of `duty_holds` that nothing renews and whose end wakes nobody: a duty's release wakes the standbys of every duty, and none waits for a read of GitHub.
  Of two reads that overlap and learn different answers on who may see a repository, nobody knows which answer is the newer.
  So the second one to store its answer ends the repository's evidence, as an event of GitHub does, and every process asks GitHub again before it answers lines.
  An answer that another one or an event has overtaken is stored too, as evidence that has ended, so that a third read which overlaps both still finds that it differs.
  An answer that differs from the stored one becomes evidence only if its read took its claim after the stored one was written, so a public one opens no file of a read that learned the repository is private.
  An answer without the repository's id is stored as one that confirms no visibility, and it sends no lines: an installation event of GitHub names repositories by their ids alone, so none could end it.
  Files are stored under the repository's name, which can pass to another repository.
  So an answer with another id than the stored one deletes the stored files of the name and ends its evidence, and so does the first id of a name that has files and no stored id.
  Each file carries the id that it was read under to the last check, which gives no lines of another id than the evidence names.
  The database holds what each read learned, because a process that knew it alone could stop before it asks again.
  Each route that runs the related-item check or the near-copy check declares `store.OwnerWeighsRelatedTerms`, because those checks weigh the words of the caller's text by the counts of `search_items`, which no request may read; the read takes only those words, in a project that the caller reads.
  Each route that runs the near-copy check also declares `store.OwnerReadsNearCopies`, because the check reads its candidates from `search_items` and `search_items_queue` in the caller's snapshot; its statements hold each candidate to what the caller sees, so a near copy that the caller may not see stays unnamed.

- Each route that answers the state of a check, records or carries a result, or reads the checks for a close or for a plan declares `store.OwnerJudgesChecks`, because a result that the caller may not see counts toward the state for everyone; the answer leaves out that result, its issue and its writer.
  A carried pass repeats the words of the pass that it was carried from, so the lists of results leave it out for a reader who does not see those words there (`core.SeenResults`).
  The row policy of `check_results` compares no words and hides a carried pass as soon as one earlier pass at the commit that it was carried from is hidden, so the texts of the results that a list names are read under the same owner rule.

- A repeat under an `Idempotency-Key` gets the kept answer only while its caller sees what that answer names (`internal/dispatch/api/usecases/request_key_sight.go`).
  All agents of a person share the person's keys, so the check asks what whoever repeats sees now; only an answer to somebody who did not see the row of the path goes back as it is.
  A keyed write whose path names no row says in `keptAnswers` what its answer names, or the server does not start.
  A write of the caller's own things or of the deployment needs no entry there.
  The start of a command run has one, because a run can be about a project: its repeat gets the kept answer only while its caller can read the run (`RequireStartedRun`).
  Where the answer also holds the run's plan, its route judges the kept answer itself (`AuthorizeStoredSuccess`).
  On the fourteen graph write routes, a kept success goes back only while a fresh read gives its caller each live node that it names (`WithholdsStoredSuccess`, `graphkit.WithholdsStoredGraphNodes`); otherwise the repeat answers `ANSWER_NOT_KEPT` at the first answer's status and writes nothing again.
  Those routes keep no 4xx under the key (`RouteRow.ReleasesRefusals`), because a refusal can name a node that another caller of the key may not read, so the repeat of a refused request runs again as a new request does.
  The removal of a document leaves no row for the gate in front to judge its repeat by, so whoever removed the document under that key passes before the gate (`ownRemovalFirst`, `internal/dispatch/api/sight.go`).
  The key is read before the row, so that neither the answer nor its time tells a removed document from a hidden one.
  An answer that names no project, and a kept refusal of a write whose path names no row, goes to the person at their own sign-in and to the agent that sent the first request, because nobody can tell from it which project its words are about.
  A repeated write of marks is asked first what a first write is asked about each target, before any of these rules, and whether its kept answer is a success or a refusal; both ask it through one function (`requestedMarks` in `internal/dispatch/api/inbox/mark_writes.go`), because any difference between the two would tell a hidden target from a missing one.
  While any project is private, the kept refusal of a broadcast that reaches nobody goes back to nobody, because it lists sessions by title.
  Any other kept refusal of a write whose path names a row keeps its status and its code alone for a caller who does not see every project (`projectKeptRefusal`).
  No rule looks for hidden names in its words: they can quote what the request sent, so the sender would learn from the difference which names exist.
  A refused result or carry, and each dry run of one, answers such a caller `ANSWER_NOT_KEPT` with its status (`refuseUnplacedCheck`), because the answer tells of a check that can stand on a hidden parent and doesn't say where it stands.
  A `404` keeps its words, because the answer for a missing row has them too.
  A refused change of an issue leaves out the hidden issues that it lists, and its whole reason where it names one outside a list (`ProjectKeptIssueKeys`).
  A result's check can stand on the issue's parent, in another project, so its kept answer needs the caller's sight of the check's issue too.

- A repeat under an `Idempotency-Key` leaves out each related item, near copy and design gate its caller may no longer read, and finds them by the member names in `KeptMembers` (`internal/dispatch/api/core/requestkit/request_key_replay_access.go`), so an answer's new member that names an item is added there, or a repeat returns the item unfiltered.
  A kept approval request of `/api/v2` is held to the rule that the next sentence gives for v1.
  A kept plan loses each reference to an issue that its caller no longer sees, and a kept approval request on v1 loses `spec_form`, which names the root of the document's tree (`keptAnswerFor`).
  A kept review of a command run's plan loses what a fresh read of the plan leaves out for its person now, and the route's own judge (`AuthorizeStoredSuccess`) cuts it after it refuses what that read refuses, in that read's order, with the one reading of the person's sight that its rows are judged by.
  It loses a hidden issue in a row's value before or after and its title, and a reason that names one says "Dispatch refused this change."
  Each cut answer that `keptAnswerFor` or a route's judge returns goes back as an uncut one does (`ReplayStoredAnswer`), and keeps what the kept answer holds behind its last brace (`KeptCut`), so neither its headers nor its end tell that it was cut.
  Two judges write their own answer: the repeat of a thread's follow writes its kept answer without a title that its caller may no longer see (`rereadFollowerTitle`), and the repeat of a run's stop writes a fresh read of the run where its caller's sight can hide a row, and otherwise returns the kept answer (`rereadStoppedGoingRun`).
  A kept check result loses `supersession` when its caller no longer sees the issue of the earlier result, and the repeat of the supersession itself is then refused as a new one is.

- An answering search resolves its current viewer and every row-derived ranking input in one snapshot, so a gate read cannot lend another snapshot's hidden issue order to its answer.
  One transaction does it, or two for a search by meaning at a past time: the second opens in the snapshot that the first exported, as the same reader (`asof.BeginImportAtOnce`).
  A search waits at most 10 ms (`searchBesideWait`) for the second connection while it holds the first, and then reads on the first alone: searches that each hold a connection and wait longer for another could stop each other on a full pool.
  The related-item check's meaning stage is the exception: it takes the keyword matches of the stage before it, and matches again only where the caller's access has changed since.
  Historical candidate bounds apply the item's owner rule before limiting rows; a stored keyword version's project label does not establish ownership of a conversation file.
  An issue-only search can answer a key without either ranker only after confirming that its project exists and is readable in that transaction; otherwise a key-shaped word takes the full search, so it reveals no hidden project.
  A full search for only an issue key keeps the same rule, and then answers from the recorded references with neither ranker.
  A present search of one bare number of at least 10 digits, with no kind named, classifies its bounded candidates by their own text outside link addresses, independently of the list that found them, so an unavailable keyword index cannot change a returned holder's lead.
  Its first statement returns the finished candidates, scores, passages and totals; the meaning search runs once.
  The same transaction reads only those candidates' current source fields whose indexed vectors match the quoted number, then projects each field separately through the Markdown parser.
  Stored document and primary-spec Markdown enters the same projection as every other current field, including displayed ask blocks and plan tasks; only link-address digits are masked.
  The indexed vector must match PostgreSQL's quoted-number rules; each whole projected field then uses PostgreSQL's text parser to find the same number without building a size-limited vector.
  A source gap containing removed markup leaves a bar between kept text spans; a gap containing only white space keeps white space.
  Addresses that stand in text keep their punctuation with their digits masked, so PostgreSQL reads the surrounding text in the same context without matching a number inside the address.
  Candidate selection, parsing and paging share one snapshot and one deadline, and the split adds no cap beyond the existing list depths.
  Other searches use the shared ranking pieces in one final statement.

- A reranked search sends the reranker only what its caller may read in the snapshot that answers the search: the search statement itself reads each hit's text for the reranker (`searchPresentPageAndTail`), so no second read can lend it another snapshot's text or an item that the caller cannot read.
  The reranker only orders the first 50 hits (`SearchRerankDepth`), and the issues that the query names by key stay first; a reranker that fails, answers no result, answers a position twice or one that is no hit of the page, or is out of time, leaves the fused order (`rerank_fallback`).
  A search whose every word is a key of a project its caller can read is never reranked: the statement that reads the query tests the keys' projects, the answering transaction tests them again where the first test failed, and both reads count in the request's access time.

- A kept attempt to deliver a message goes back to a caller who may not read what became of it (`access.AttemptClause`) as the message's first attempt, as that was committed: the agent that wrote the message still reads it after the one that it wrote to is hidden.
  A new attempt gets the same answer, because its number and its time tell whether the first was still open; for the same reason a route that names a later attempt answers such a caller as if there were none.
  A kept broadcast names no recipient once one of its copies went to such an agent.

- The store decides at each boot how keyword search ranks, from the database alone: BM25 where the database holds the extension `pg_textsearch`, PostgreSQL's built-in text search where it does not.
  No setting chooses, since a setting could contradict the database.
  It reads whether the server loads the library from `pg_textsearch.library_version`, because a login with no special rights cannot read `shared_preload_libraries`, and an unloaded server still accepts the extension's other settings.
  A run of migrations decides under the migration lock.
  A server that leaves its migrations to `envoy-dispatch migrate` decides again at its boot without that lock, which the next release's run can hold for a whole index build; that boot is the only one that sees a library gained or lost between two releases.
  The store creates the extension itself, since a recorded migration never runs again, and leaves the statement out of the landed files in memory, so the files keep their checksums.
  In the same way it lets a login that may not update the extension `vector` pass the one migration that updates it, since every query runs on the older version.
  A database that holds the extension on a server that lost its library is refused before any migration: every read and write of a table with a `bm25` index fails there.
  A boot that finds the extension, or creates it, ranks with BM25 at once, and an answer is marked `indexes_building` while a search index is not built, other than `search_items_author`, whose lack leaves nothing out, and the `search_items_project_kind_*` ones, which only the lists and the counts of a filtered meaning search read, unless the question holds stop words alone or the answer's meaning half already marked it.
  So a database moves from one ranking to the other with no state of its own: the mark says what an answer can miss, as in every other index build.
  Both rankings read one table, `search_items`, and differ in one statement, so a move copies no data; what follows the candidate read does not know which ranking ran.

- Each search of the present turns `pg_textsearch`'s shared cache of an index's unwritten rows off for its whole transaction (`pg_textsearch.memtable_cache_enabled`), because a search that finds a row which the cache lacks waits there for every other search that reads the index.
  The search then reads those rows from the index's own pages, with the same scores.
  The setting stands in the lists that open the transaction (`searchKeywordScan` and `searchMeaningScan`) and not in the settings of the candidate read, whose reset gives the transaction the server's value back after that read.
  A search at a past time leaves the setting out (`BeginSearchScan`), because it reads no `bm25` index.
  A release of `pg_textsearch` that drops the setting and keeps its prefix reserved makes PostgreSQL refuse every search of the present, so an update of the extension checks that the setting is still there.
  The same check covers `pg_textsearch.default_limit`, which the one keyword list sets before some of its reads (`keywordListFirstBatch`): without that setting, each search that sends it fails.

- The tables of personal tokens (`agent_tokens`, `agent_read_tokens`) hold every person's tokens, so the routes that list, make, change and revoke tokens touch only the rows of the acting person, each under an owner rule of its declaration.
  One route is the exception: `DELETE /api/v2/tokens/{id}` ends a token of the acting person, and for an administrator the token that it names, whoever's it is, under the rule `store.OwnerRevokesAnyPersonalToken`.
  It answers every id that the caller may not end as it answers an id that is no token.
  It judges the caller before it reads what an `Idempotency-Key` holds, so what another credential of the same person sent under that key changes nothing for a refused caller.
  Two general rules still can: in a named invocation a refusal lists the person's own earlier steps, and a `Dispatch-Going-Run` header that names no live run of the caller is judged before this, with a look at the key.
  It also judges the kept `204` itself, since otherwise another credential that reaches the token would not get it (`RefuseOtherWriter`).
  It gives the administrator no access to the projects of the token's owner.
  An administrator's credential that lists projects, or that lost every project it listed, ends only their own tokens there, since an agent that was set up for one project could otherwise end anybody's.
  So does one that holds `approve` alone.
  A personal token that lists projects makes a writing token only with a list, and gives a token without a list only scopes that the changed token already holds, so it can neither make nor widen a token that this limit does not bind.
  Owner and administrator revokes share one function and invalidate the same identity-cache entry; a repeated revoke preserves the first revoker and time, while an earlier build's revoke keeps its unknown revoker.
  Where an answer needs a token's name or scopes that its own record lacks, `asks` reads them through `access` from the reader's own rows, under a rule that the route declares, so a record that names another person's token gives neither.
  A token's list names private projects, so a request that the person does not make at their own sign-in lists, changes and revokes only its own token and those whose listed projects it all sees, and gets the stored answer of a repeated write only for these.
  In the person's own history such a request can still read the name of another of their tokens, or the scopes that an old answer lacks, but no list of projects and nothing of another person's token.
  The person's own sign-in reaches every token, so that they can revoke one that lists a project they have lost.

- A run of the command bar reads with the rights of the credential that started it, and nothing holds it to the project that it was asked in.
  So the project opens no run: once one is private, a run goes to its person at their own sign-in and to the personal token that asked it, each only while they see every project that the run, or a run that it continues, names or was given something of.
  A limited member is held to this and to the rest of this rule while every project is public too.
  `goingrun.NoteSources` notes the projects of each answer of Dispatch on the run, under the run's lease, before the worker gets the answer, and an answer whose projects cannot be noted stays with the server.
  These are the projects whose keys the request and the answer name, as far as the run's caller sees them.
  An answer that does not say which, as the roster's and the priorities' do not, notes each project that the caller sees.
  So does an answer that shows where an agent works, since its session's title can hold another project's words, and a refused change, which can quote a document that the request names by its id alone (`goingSources`, `internal/dispatch/api/going/going_run_sources.go`).
  The worker in the server decodes no agent's title, so its answers note the keys alone (`changeWork.answer`).
  Public projects are noted as well, since one can turn private later.
  A server before shape `store.GoingRunShapeWithSources` notes none, so a run of an earlier shape can lack projects of what it was given then.
  Its reply can hold a private project's words, so nobody held to this rule gets such a run or one that continues it, and the token also loses its runs while its own list names a project that its person does not see.
  `visibleRun` (`internal/dispatch/goingrun/run.go`) is the one condition for that, and each function of `goingrun` that reads, locks, stops or follows a run for a caller takes the caller, not a login.
  A repeated approval or undo asks it before its kept answer goes out, a refusal as well, since a refusal can quote a document (`authorizeGoingPlanKey`).
  A start about a project or an issue that its asker does not see is refused then, as one about a name that nobody made is (`requireSeen`), and so is a question of the older bar about such a project.
  A run recorded about a hidden project would be missing for its own asker, and one about a made-up project would not, so the two would tell which of them exists.
  `goingplan.PlanOf` takes a login, so for a caller it is called only behind such a read.
  The worker that holds a run's lease reads without that condition (`ReadLeased`, `ReadContext`, `PlanOf`), because what the worker writes is held to whoever reads the run.
  The earlier turns of a conversation are the exception: `EarlierTurns` gives the worker none once the run's caller may not read the run.
  `asked_by` names the personal token that asked, since every personal token of a person writes as the same author; in `going_requests` it can also name a session.

- The reference graph is the one source of who asked the command bar, when, in which project and in which conversation.
  `going_requests` and `going_runs` repeat only what a list, a limit or the row's protection needs, and the database keeps these columns: it fills them from the graph at the insert, and at the end of the transaction it refuses a row that differs from the graph or has no node.
  So the server writes the node before the row and names no value for such a column, and no other SQL works one out.
  A short answer and its parts are read from the graph alone, through the views `going_request_facts` and `going_request_parts`; their other columns and `going_events` are written for a server of the release before.
  Only three parts of the server read those: the graph's backfill, its census, and the write of a part where a server of the release before left the answer without a node (`graphstore.WriteRun`).
  An answer whose `going_requests` row is gone is answered to nobody, although its node can still be there: the rows that say what the answer quotes went with that row.
  A writer of a part locks the run's node first, because the newest part of the graph decides the next number and whether the answer has ended.
  `internal/dispatch/store/README.md`, "Columns that repeat a fact of the graph", holds the rules and says how to add such a column.

- Each function that a trigger runs to keep `priority_members`, and each function it calls, runs as its owner, with `search_path` set to `pg_catalog, public, pg_temp` (`pg_temp` last, so a caller's temporary schema names no type or table a body reads) and every table named with its schema, so a writer whose row security shows it some projects still computes the projection from every issue.
  Those triggers are on `issues` and `priority_tuples`, except the one that keeps `newest_event_hour`, which is on `priority_members` itself.
  None of them grants `EXECUTE` to `PUBLIC`.
  `dispatch_app` alone may call two with their owner's rights: `priority_members_lock_shared`, which the trigger on `events` calls with the writer's rights, and `priority_members_recompute`.
  The priorities read names none of them, so it reads the projection with its caller's rights (`TestThePriorityMembersKeepingFunctionsRunAsTheirOwner`).

- Each trigger function that marks a write for the search upkeep's worker (`search_upkeep_*`) runs as its owner, so the mark does not depend on what the writer may see.
  A request writes no table of the search upkeep itself: `dispatch_app` may execute the functions that write a text's windows (`internal/dispatch/store/README.md`, "Row security").

- A trigger function can run code supplied by the owner of the table to which it is bound, so a function that runs as its owner is not safe merely because it returns no data.
  PostgreSQL checks `EXECUTE` when the trigger is bound, not when it fires.
  So one migration revokes public execution on a fixed list of trigger functions from Dispatch's earlier migrations, and only after its commit a second one refuses a role's named right to execute one and existing bindings on another owner's tables, and gives a function its owner's rights.
  A trigger in a transaction that has not committed is in no catalog the migration can read, so the second one waits, through the runner's retries, for each open or prepared transaction that holds the lock of `CREATE TRIGGER` on a table that is not the owner's own, or whose owner nobody can read yet.
  A trigger function added after that list was derived should revoke public execution itself; one that runs as its owner must.

- No index of `priority_members` covers `last_seq`, `last_event_at` or `last_event_at_seq`, in its keys, its included columns or its predicate (`TestNoIndexOfPriorityMembersCoversAColumnEachEventWrites`).
  Every event of a member issue writes the three on each of its rows.
  If an index covered one, no such update would be heap-only, and each index of the table whose predicate the new row meets, that one included, would take an entry at each event.
  The priorities read orders by `newest_event_hour`, which changes only where an issue's newest time falls in another hour, and takes the newest time from the rows of that hour.
  A row whose stored pair does not name its `last_seq` has no hour, and the read dates it from its issue's event of that number.
  A member with no event has no hour and no date, since the read looks for an event only where `last_seq` is above 0.

- `issue_last_event`, each issue's newest event id, is written by the statement triggers on `events` and the event append's upsert alone; `changed_after=` reads it, and no column of `issues` carries it, so the append's update of `issues` stays heap-only.
  `issue_folds`, each issue's key and title folded as the Board's `q=` matches them, and `issues_never_appended`, the issues at `last_seq` 0, are written by `ENABLE ALWAYS` row triggers on `issues` alone, in the writing transaction, and each is filled by its migration in one transaction with its triggers; the append, which writes `last_seq` from one value above 0 to another, runs neither trigger's function.
  `issue_list_times`, each issue's `updated_at` and `closed_at`, is written by two row triggers on `issues` in the writing transaction, and its migration fills it in one transaction with them; they are not `ENABLE ALWAYS`, so a write that fires no trigger must write its rows here too.

- `person_answers` holds one narrow row for each answer and each reply of a person, and `GET /api/v1/me/answers` and `GET /api/v2/me/answers` count and page a person's list from it; they read `events`, `comments` and `asks` for the items of the page only, except that, for each row that they count, they also read the row's event or comment and that item's ask, to test its reader's access (`access.ItemClause`), which `GET /api/v1/me/answers` skips for a reader who sees every row (`access.SeesEveryRow`).
  With a `root` filter, or the `label=` filter of v2, the read collects all the person's rows in that tree, or on an issue that carries every picked label, first and takes the count and the page from those.
  PostgreSQL cannot estimate how many of the rows a tree or a label holds: a page cut straight from the list is planned as if half of them match, and compares each row it passes with every issue of the tree.
  Only two functions make its rows, `person_answers_keep_events` and `person_answers_keep_replies`, which the triggers on `events` and `comments` call in the writing transaction.
  The read may trust it because a server of the release before fires the triggers too, and an answer that two events carry is held by its lowest event id in whatever order the two are met.
  Triggers on `asks` and `artifacts` move an item's owners with the ask or its document, and a deleted ask takes its rows by the foreign key.
  A row holds what the list is ordered and filtered by, and never what can change with no write of the item, the ask or its document: the reader's access to the item's project (`access.ProjectClause`) and to its ask (`access.ItemClause`) is tested when the list is read, in the count and in the page, the labels of the item's issue are read from `issues` then too, and the root that an item names is walked for the page.

- `person_nodes` holds one narrow row for each node that a person wrote or received (`GET /api/v1/people/{login}/nodes`, `GET /api/v2/nodes?person=`), and `person_node_hours` counts its comments by project and UTC hour.
  They are the source of nothing: each value is computed from `graph_tuples`, `comments`, `issues` and `artifacts`, and can be made again.
  They answer only a reader from whom nothing is hidden (`access.SeesEveryRow`): a full member, while no project is private and none is being prepared to be private (`dispatch_privacy_active()`).
  As soon as one is, that holds for no person, a member of the project included, and every page comes from `graph_tuples`, as the item after the next one says.
  A kept row cannot answer such a reader, because it says that the person received a node and not through which session, and whether a reader sees a session follows from every project that the session touched.

  | Table | What it holds | The nearest table | Why that one cannot do it |
  | --- | --- | --- | --- |
  | `person_nodes` | each node that a person wrote or received | `person_answers` | Each of its rows needs a question, and most comments of this list stand on none. |
  | `person_node_hours` | how many of a person's comments fall in each hour, by project | `person_nodes` | Each page would count the whole list again for its total and its place. |
  | `person_node_notes` | what one save still has to bring up to date before it commits | none | A queue of owed work is worked off after the commit, and this table is empty by then. |

  A reply to a question stands in both `person_answers` and `person_nodes`: the first says what it answered and with which token, the second that the person wrote it.
  A page adds up the person's hours for its total and its place, and reads the entries of its own hours alone, so its cost grows with the hours of the history and not with the list.
  It sums the hours by day, and looks at single hours only in its own days: a running sum over every hour of a long history takes longer than a page may.
  A comment that is gone or that only its author may see keeps its row and its count: the read finds the few such comments of the whole store first (`refs.UnlikeComments`) and takes them off.
  An entry of any other kind is in no count, because it can enter or leave the list with no write of a tie, so each read judges those one by one.
  A row of a kind that no list shows says so in `listed`, and the pages leave it out.
  Whether a person's page exists for a reader is a question of its own, because a person can hold only such nodes: it asks the projects of the hours, and then each row outside the counts.

- Only `person_nodes_bring` writes the rows and the counts: the triggers on `graph_tuples`, `comments` and `artifacts` call it in the writing transaction, and the release pass `person-nodes-fill` for what was stored before the triggers.
  Once that pass has ended, no later release runs it again: nothing compares the rows with the graph, so a pass of a new name repairs once what a fault of a trigger left wrong.
  A repair by hand of comments or of a document's project can also leave a row wrong: the header of `20261231213002_comments_person_nodes.up.sql` names the two cases and the call that puts them right.
  The function reads the graph again instead of trusting what the write says, so the order in which the writes of one person commit does not matter.
  The writes of one person take turns, on a lock that a transaction takes in the second round of its commit, after every trigger that waited when the commit began.
  So a save holds a person for the last milliseconds of its commit, and none of its triggers asks for a lock after that; a commit-time trigger that starts another one with a lock of its own would let two saves wait for each other (`TestNoOtherCommitTimeTriggerRunsBesideOrBehindPersonNodes`).
  The tie of a session to its person comes from `graph_tuples`, and never from `session_owners`: a token that may only record results writes no row there, and its session's deliveries are in the list all the same.
  Each write that a session proves states that tie again, so a save looks at the session's deliveries only where the tie differs from the one before it.
  Then it reads them from `graph_tuples_person_nodes_in` alone: without that index, the first tie of a session with thousands of deliveries runs past the limit of a statement.

- For a reader from whom something is hidden, the list of what a person wrote and received comes from `graph_tuples`: the read steps from one session of the person to the next and reads the newest `alias_of` tie of each, since each write that a session proves states its tie again, so a session holds dozens of equal ties.
  It takes no session from `session_owners`: a token that may only record results writes no row there, and its session's tie counts for the list all the same.
  Only a delivery to a session that the reader sees puts a node on the list, in its rows, its total and the relations of a row: otherwise the list would say that the person has an agent that the reader may not see.
  Such a reader sees no session that has neither an owner nor a project on record, so its tie does not count for them.
  Each page reads the whole list, so a person's longest list takes such a reader seconds, on every page.
  The sessions, the deliveries to them and what the person wrote come from `graph_tuples_person_nodes_in` alone, because the longest list has more than 200,000 of them and a visit to the table for each takes longer from disk than a statement may run.
  A column that this read needs and the index lacks brings those visits back.
  While the index is missing, a step can read every tie of the person: a person with a few hundred sessions waits a little longer, and the longest list runs past the limit of a statement.

- An issue's key is its project's key, a hyphen and its number: the create path makes it at the insert from the project's key and its `next_number`, and no server write changes an existing issue's `key` or `project_key`; a project's key holds no hyphen (`contracts.ProjectKeyPattern`).
  The trigger `issues_key_has_project_prefix` guards it in the database: an update of either column of `issues` that leaves a key outside its project's key fails with `check_violation`, whatever the statement's form.
  The `/api/v2` list's `roots=`, its cut of inherited `advances` (`v2_cut_roots`), the index `issues_cross_parents` and the parents and priority sources that the `/api/v1` issue list hides from a reader read an issue's project from its key and read no row of it, so each rests on that invariant.
  So do the v1 list's `parent=` and the blockers it names, the priority listing, `/api/v1/issues/resolve` and the issue map.
  So do two access clauses, `access.MessageClause` for a message and `access.ItemClause` for a comment or an ask of a references read: each reads the project of the item's issue from the item's `issue_key`, a foreign key to `issues` (`access.KeyProjectSQL`).
  `GET /handoffs/{id}` reads a handoff's project from `handoffs.issue_key` in the same way.
  A references read decides in the same way whether its reader may be told an issue's parent: it reads the parent's project from `parent_key`, also a foreign key to `issues`.
  So do the lists of a person's answers and reviews for each parent on the way up to the `root` that an item names (`refs.IssueWalks`).
  So do the lists of a person's reviews, the Inbox and `GET /api/v1/asks/open` for another issue that a row names above its own (`parent_issue_key`, `priority_from`): `core.IssueKeySeen`, and `access.ProjectClause` with `access.KeyProjectSQL` in the statement of `GET /api/v1/asks/open`.
  `GET /api/v1/me/state` reads the project of each issue that a person marked from its key too.
  The list of a person's marks reads an issue mark's project from `user_issue_state.issue_key` in the same way.

- A row of `user_threads` without `read_through` gives its person no part in the thread, and a row without `project_key` is a conversation with an agent.
  Both columns are `not null`, so the schema refuses both kinds of row, and the rules below let a later schema permit them.
  A read of a thread's people or marks asks `store.ProjectThreadPartSQL`, unless its own conditions already leave such a row out.
  A list of the Inbox leaves out a row without a project by its check of access, and `unseenThreadsStatement` names no such row as hidden.
  A write that marks a thread as read or dismissed, or takes a dismissal back, passes over both, and takes no lock of their projects, issues or documents.
  Another person's reply leaves a row without `read_through` as it is.
  The person's own post gives it a part, and so does a mention of the person in a new post, if they can read the project and the writer may see them there.
  A mention that an edit adds gives no part.

- An issue-tree page reads block text, authored order and rendering context from one indexed document revision in its repeatable-read transaction.
  A deferred index is retryable; an address the graph cannot project is not pending work, so it cannot keep the whole issue read waiting for an index that will never place it.
  Current reference reads keep serving their retained indexed blocks during a rebuild, so their container reads do not require the issue-tree read's non-null revision marker.
  Forward children, their counts and branch authorization share qualified placement through current graph edges and relational document or item ownership.
  An owner identity alone grants no branch access: each reached owner must satisfy the reader's visibility, access and lifecycle rules.
  Direct container branches and their descendants can be authorized through visible stored block ancestry even when the default typed-block projection omits them.
  Ordinary, Plan-view and child-issue pages prepare one candidate's complete display fields only when admission reaches it, within the remaining serialized allowance.
  The allowance charges every tree occurrence and cursor; a rejected candidate stops later display preparation.
  Uncached trees are size-checked before full JSON-shape expansion, and cached trees are length-checked before assignment.
  These bounded reads construct cold display trees within the transaction instead of acquiring another pooled connection for stored trees.
  Footnote stand-ins use checked exact escaped input length before construction, separately from the final emitted tree's allowance.
  That temporary bound includes the indexed revision's actual labels, including legacy readable documents, rather than the current write-growth limit.

- The `/api/v2` issue list holds its reader's access rule: no row names or counts an issue its reader may not read, and a walk up or down a chain stops at the first such issue.
  The walks of the lists of a person's answers and reviews stop there too: up to the `root` of an item, and down from the issue that `root=` names (`refs.IssueWalks`).
  A row's inherited priority is the exception: `resolved_priority` and `priority=` read its whole parent chain for every reader, as the issue read does, and `priority_from` is null where the reader may not read the project of the issue it names.
  An issue's own read, the answer of a write of it and a kept answer that is repeated cut inherited `advances` as the list does (`core.AdvancesTermsSeen`), in `/api/v1` too; the `/api/v1` list keeps an entry that comes through a hidden issue.
  A continued list (`continuation=true`) holds the rule at its first page, which keeps the keys it read under it, and every project its reader saw, for 15 minutes; a later page reads only those keys, and is refused where its reader does not see one of those projects: with `410 PAGE_TOKEN_EXPIRED`, judged before the token's place and filters, so that no answer tells of the list, or with the `404 PROJECT_NOT_FOUND` of a project route whose own project it is.
  The filters are judged before the place, so that a credential that may not send `pinned=true` or `unread=true` cannot find the length of its person's list by changing the place.
  A list without `continuation=true` keeps nothing between two pages: the `page_token` in its `next` holds the values of the last row in the list's order, and each page applies the rule anew to the rows behind them.
  That token is not signed, so an order holds only values that each reader of the list may see.
  These `/api/v1` reads hold it too: the issue list, `issues/resolve`, the issue map, and an issue's own read with its parent, its children and its blockers.
  They leave out a blocker that their reader may not read, and `eligible` of `/api/v2` still counts it.

- A list of `/api/v2` states its orders on its route's row (`Orders`), and which of them no change moves (`Fixed`).
  An address with cases states none: each case is paged in the orders of its own entry.
  The server opens the page that the query names in such an order before the handler runs, whether its decoder or Huma read the query, and refuses a `page_token` of another list or other filters (`OpenPage` in `internal/dispatch/api/core`).
  A list of an operation takes that page in its handler (`internal/dispatch/platform/resource`).
  The list's statement takes its `ORDER BY` and the condition of the rows behind a place from the same order (`internal/dispatch/platform/keyset`), so that the two cannot differ.
  `OwnPage` on the row names the queries whose page the list reads itself: an issue list's `changed_after`, and the token of a continued list.

- A strategic priority belongs to no project, so every full member reads each one, and a limited member, who reads only what their projects hold, reads none.
  An issue goes to a limited member with `advances` empty and `advances_revision` 0, since a revision would tell that the issue has had a priority (`core.WithholdPriorities`).
  That holds while every project is public too, in each answer about an issue and in a kept answer that is repeated.
  The lists of an issue's events and an events view empty an `issue.*` event in the same way: its `changed` still says that the priorities changed.
  The rule `idle` of a closed pull request still says that the issue has a priority; neither says which.
  No copy of an issue's event that goes to the hub holds the two members, whoever gets it (`outbox.unpublishedFields`), so an agent that wants an issue's priorities reads the issue with its own login.
  The `/api/v2` issue list filters by what its reader reads, so `advances=none` keeps every issue for a limited member and any other value keeps none.
  A limited member's write of an issue leaves the issue's own priorities as they are, whatever it names, and so does their undo of a command run.
  The priorities that an issue takes from its parent follow the parent, also when a limited member moves the issue.
  A plan stored while its person was a full member goes out without the priorities in what it shows once they are a limited member (`PlanBackend.ReleaseRow`, `PlanBackend.TellKeptForAPI`).
  The ids that the plan's own arguments name stay.
  An issue's own rank, P0 to P3, is no strategic priority, and every reader of the issue reads it.

- A document write hands its parsed tree and prepared task-run metadata to version recording in the same document-serialized transaction.
  Recording parses neither the new text nor an earlier version's.
  A version's task runs continue those of the version before it alone, stored or queued by the same write; after a version with text that stores no task runs, it stores none.

- A save stores its version of a document whole, and nothing writes another text into a stored version.
  The version pass of the `worker` role later turns older versions into deltas, each against a later version, and leaves some of them whole, so that no version is more than 15 steps from a whole text.
  A direct read of `artifact_versions.markdown` silently returns null for a delta, so Go readers of version text call `versions.Text` or `versions.TextOf` (`internal/dispatch/versions`), and SQL readers call `public.artifact_version_text`.
  That SQL function refuses a rebuilt text whose SHA-256 is not the stored one.

- A table derived from other rows is kept in one of two ways.
  Row or statement triggers on the rows it derives from write it in the writing transaction.
  Otherwise it is kept from a change source that already carries each change - an owed table its writers' triggers fill in their own transactions, a NOTIFY, a cursor - by a loop that source wakes, which also runs a pass at boot and after each LISTEN of the process's listener hub, since Postgres replays no notification sent while nothing listened.
  Each such loop's wake is registered on that hub in `cmd/dispatch`'s `configureWakes`, before the hub runs, and passed to the loop, so the wiring of every loop is in one place and a test hands a loop wakes of its own.
  The delivery live hub hears its channels there too, on a goroutine that also serves the document rooms and the access checks, so its handlers only decode and keep what they heard, and never take its lock.
  A loop's own timer checks liveness at constant cost, and does not rescan or rebuild what a change source can name.
  Three loops do that work on a timer: the refresh of the search term statistics (`search.RunSearchTermStatsRefresh`), the count of the lengths of the search items (`search.RunSearchItemLengths`), and the announcer of deploys (`delivery.RunDeployFanOut`), which also looks once a minute for one that no wake named.
  The readers of the event log need a timer that does more: each process reads the newest event id every 125 ms and wakes them (`events.LogWaker`), because a NOTIFY for each event write would take one lock of the whole instance, because the readers of an event run in other processes than its writer once the roles are split, and because the rollback of a transaction that held the event horizon back sends no notification.
  Neither an append nor an insert into the search queue notifies `dispatch_events`, so only that read, and each new connection of the process's listener hub, wakes those readers, the relay of the live feeds among them.
  So the relay nominally reads an event for the open pages within 125 ms of its commit.
  That is the period of the read, not a bound: a read that is slow, fails or is cancelled after a second leaves its wake to the next.
  The process looks at the search queue in a statement of its own, after it has woken the readers of the log, so that a slow or locked queue keeps none of them asleep.
  The read of the event log proves a safe horizon of its own, so its wake can come while a reader's horizon still stands below an event, and a transaction that then rolls back brings no other.
  A reader that must follow its horizon therefore asks for another pass itself while the horizon is held back: the keyword fill (`rereadFirst`) and the suggestion outcome sweep.
  A deadline passing and a process dying write nothing that a change source carries, so the maintenance sweep (`usecases.RunMaintenanceSweep`) finds on a timer the request keys and DPoP proofs past their windows and the answer runs past their deadline, and the delivery sweep (`conversations.RunDeliveryResume`) the owed mentions that can no longer be sent.

- A reader of the event log stores no position above the safe horizon (`events.Horizon`), since an event at a lower id can still commit.
  The delivery live hub acts on a committed event without waiting for an older write that is still open: it keeps the events it took above its position in memory (`events.Taken`).
  A hub that starts only marks them as taken, since it reads every view after that.

- A PostgreSQL notification says that something changed, and not whose it is, because every login that can connect to the database can `LISTEN` on every channel and no right forbids it.
  So its message is empty, a fixed word, or the number or random id of a row, and the server that hears it reads the row.
  A number names nothing to a login that read the table before, because one counter for all projects gives it and each write makes a new row.
  `TestEachChannelCarriesOnlyWhatItsEntryAllows` (`internal/dispatch/pgchannels`) holds an entry for each channel, with the reason for each message that says more.
  `delivery_freshness` says more: two times and a fixed sentence.
  `dispatch_event_commits` carries, for each event just committed, its number and the moments it was written and committed.
  `dispatch_doc_awareness` carries who has which document open while a server has lost NATS, under the seal of the room bus.
  A server drops a message there that has no seal.
  On the other channels it also takes the message that the build before sends, which can hold a key.

- A process's live event readers and relay share one safe horizon and one set of observation marks, so they can reuse proof that earlier event writers have ended.
  The API supplies that shared state to the relay in `internal/dispatch/events`.
  A separate horizon or set of marks would repeat observations and break that reuse.
  The API depends on `events`, while the relay depends on caller-supplied operations rather than API types, so event transport does not own HTTP policy or server lifecycle.

- The relay has a second feed for a reader that needs to know that an event committed and needs no order, such as a live list: `SubscribeCommitted` hands on each event as it commits, while the ordered feed waits for the safe horizon.
  Only while such a reader subscribes, the relay reads above the horizon at each wake, of which `events.LogWaker` gives four a second while a write holds the horizon back, and again when the limit of 10,000 below had cut a read short and the ordered feed has since made room.
  These statements run beside the ordered feed's own, and one starts only while the shared pool has another free connection.
  One that fails, or has no answer in 500 ms, is sent again after a wait of 10 to 250 ms.
  A late one stays in PostgreSQL until its cancel arrives, so that wait begins only once the driver has ended it and cleaned its connection up (`readEventsAhead`), and one read ahead runs at a time.
  The driver tries that for at most 15 s, and not at all where the connection itself broke.
  A statement that no cancel reached then runs on, to its role's `statement_timeout` at most, and the next one can run beside it.
  A request that takes the other free connection in the same moment can make the ordered feed wait for the read ahead's connection, for the 500 ms and that cleanup.
  The ordered feed later hands on what the read ahead did not, so each event comes at most once.
  The relay remembers at most 10,000 events that it handed on ahead, open gaps included, and at most 1,000 of these gaps.
  While a write stays open past one of these limits, the events beyond it come with the ordered feed.
  The start of the relay waits for the horizon, so the first subscriber of either feed waits for the writes that are open then.
  A read ahead begins only after the ordered feed's read has succeeded, so an ordered read that keeps failing holds back both feeds.
  Every event of this feed carries the payload its writer stored, so its reader takes the fields that the ordered feed reads from other rows, such as a post's deletion mark, from those rows.
  That payload also holds fields for the server alone, such as `result_sources`, `event_projects` and each reference's `project`, so its reader passes no payload on, and sends a page only what `EncodeLiveEvent` makes of the event.
  The feed checks no access: its reader checks that a person may see the event and each project its references name before that person sees anything of it.
  A reader that sends its events to a page first cuts each one as the live socket cuts those of the ordered feed (`EventCut.apply`, `internal/dispatch/api/core/event_names.go`), since both feeds give the same names.
  A closed feed means that events may be missing, so its reader subscribes again and reads its list again.

- An event ID names two events once a reset of the log has restarted the IDs, so the relay and the safe horizon know the log by an identity: a hash of the file numbers of `public.events` and `public.events_id_seq` (`store.StorageIdentity`).
  Each supported reset, a truncate that restarts the IDs or a delete with `alter sequence ... restart`, gives the sequence a new file; `RaiseIDs` keeps both files.
  That delete and its restart belong in one transaction: between two commits the log is empty and still the same log, so `/auth/whoami` can hand out a position of the old one.
  An observation of the horizon, a page of the ordered feed and a read ahead each read the identity in the statement that reads their events, so both are of one log.
  An observation of a new log forgets what the horizon held.
  The delivery live hub therefore observes the horizon as it starts, after it has read the log: an old log's horizon would move its position past an event of the new log that is still open.
  A relay belongs to the log it began on: it checks the identity of each read before it hands an event on, and ends both feeds when it finds another.
  The start of a relay and the start of the hub each take several statements, so each reads the identity before and after them; an identity never comes back.
  Once the new log has grown past an old horizon, no comparison of IDs shows the reset, and an event below that horizon can still be open.
  A batch of the keyword fill therefore carries the identity of the log that its horizon was proven in, compares it after it reads the events above its cursor, and writes nothing where it differs.
  A batch of the fill that reads old events again makes no such comparison: it moves no cursor, and the next batch checks the cursor's event.
  A statement that rewrites the table, such as `vacuum full`, also makes a new identity: the feeds end, and their readers subscribe again.

- A check's `ci_check` names an individual CI job, not a merge gate such as `merge-bot` or `merge-window` (`INVALID_CI_CHECK`): their verdict depends on approved heads, so waiting for either as approval evidence would create a cycle.
  Dispatch accepts an agent result only at the repository and commit where it verified that the job had no runs or only skipped runs.
  The whole-suite job named `ci` provides repository CI evidence, not evidence for an individual check; a map entry cannot give it authority over that check.
  A counted run takes precedence at that repository and commit, even if it arrives after the agent's result.
  Expiry of the listener record does not restore a superseded result.
  A ci-ok run that started at or after 2026-12-19T02:00:00Z proves no check, since ci-ok is a roll-up of every job and a check names the job or target that proves it, and the ci-ok runs from before then still decide a check whatever later ci-ok runs its head holds (`CIOKEvidenceEnd`, `internal/contracts/ci_ok.go`):
  the one selection of a check's runs holds the rule for the results read, the check states settler and the merge gate alike (`internal/dispatch/cichecks`).
  A document write that introduces a `ci_check` naming ci-ok is refused, and settlement deletes one a browser introduces;
  a check the document held with it in its newest version from before 2026-12-19T02:00:00Z keeps it.
  Dispatch records GitHub's commit statuses;
  the listener records the statuses its App's webhook delivers, the terminal ones, onto the records it holds of their commit, since a status names no pull request, and with `ENVOY_GITHUB_CI_COPIES=on` it publishes those statuses' copies.
  A commit status and a check run of the same name stay separate entries, so one cannot retire the other.

- A results read discovers whole-read requests before persisting them in one conditional batch.
  Close preflight uses that discovery without flushing on the pool; it persists a nonempty batch in a short transaction that takes none of the close action's commit hooks but the fence's check of a daemon's close, so a refused close stores the refresh without committing its Idempotency-Key.
  Dry-run, read-only and at-cut reads add no refresh writes.

- A close of a Verification that nobody approved, where the close does not write that document itself, starts from the block index and only takes results away.
  Where the document is what its latest version holds and that version is indexed, each check keeps its row.
  Otherwise a check keeps its row only where its text is the row's, differs from it in `branches` alone, or is one that the settlement's rule takes for another renderer's spelling; no recorded result counts for any other check.
  An edit that only an open room holds can still be lost, so a pass counted for it could leave the issue closed on other words.
  A `PUT /api/v2/issues/{key}/state` that writes the document in its own transaction compares the words that it writes.

- A write that Postgres ends with a serialization failure or a deadlock runs again from the request as it arrived, for at most three runs in all, and is then answered `503 WRITE_CONFLICT`.
  The server gives that answer earlier if the time for the request ends first, a document room that an attempt failed does not come back, the request's body could not be kept, or the client leaves.
  The whole handler runs again, not one transaction, because what a handler read before its transaction can be stale too.
  It runs again only before it made anything durable or sent a byte of its answer, so no repeat stores a write twice.
  The attempts of one request share the claim of its `Idempotency-Key`, the facts of its admission and the bytes of a prepared upload that a handler has read, and nothing else that a handler or a callback sets.

- For a request's write and for a document's settlement, a commit that is not proven to have stored nothing (`store.CommitStoredNothing`) fails each document room that it wrote or flushed.
  A repair that was put into the open room and then not stored fails or closes that room, also where its transaction rolled back before the commit.
  Any other commit of theirs that stored nothing, and any other rollback of theirs before the commit, gives back the rooms' writer slots and fails no room, except that a background settlement that fails three times in a row fails its room.
  A room's own append of a browser's updates fails or closes its room whenever its commit fails, also when that commit stored nothing.
  A failed room is evicted, and the next access loads the stored state.
  A new attempt waits, with no transaction open, for the rooms that the last one failed.

- Dispatch's CI intake writes a Postgres CI record from the listener's copies of GitHub's CI deliveries on `ENVOY_CI_COPIES`, its receipt of each copy on `ENVOY_CI_RECEIPTS` and the repair's answers on the GitHub lane, through the durables `dispatch-ci`, `dispatch-ci-receipts` and `dispatch-ci-notifications`.
  The intake binds the `dispatch-ci` and `dispatch-ci-receipts` the topology declares and creates `dispatch-ci-notifications` itself;
  it deletes and changes none of them, because deleting a consumer of an interest-retention stream can remove its unread messages.
  Do not delete the first two as a repair either: each of those lanes stops until an operator creates its consumer again.
  Only the intake writes the CI record: the repair (`internal/dispatch/cievents/repair.go`, run by the delivery reconcile's pass) reads from GitHub each object that a later event proves owed, each commit status of an open pull request's head that a recorded gap in the lane holds, and each object whose copy is proved lost, and publishes GitHub's answer on the lane for the intake to apply, so a repair and a delivery of one object are ordered by the record's one rule, never by which arrives first.
  The pass closes a recorded gap once the intake has applied a copy that was published after it (`endGaps`), because the intake itself closes one only after a fetch that brought nothing.
  Under steady deliveries no fetch may be empty for hours, and until the gap is closed its statuses go unread and the next loss widens it.
  The update compares `gap_to` in its own `where`: it waits for the intake's lock on the row, and a loss that the intake records meanwhile must keep the gap open.
  The copy must be later than `gap_to`, not as late, because a stream that went back within its epoch gives the gap and the intake's position one time.
  A completed job failure can reach the daemon before the suite settles, including a whole-suite job a check's map names.
  `check.state_changed` carries that failure as evidence without making it the check's verdict.
  A plan, step or role-holder change can change whether an absent-job result counts.
  Its write marks the issue that owns the check for publication and the merge window in the same transaction.

- The loss recovery asks GitHub for commit statuses 20 to a query (`internal/dispatch/cievents/repair_groups.go`), because a pass has a hundred requests and an outage of hours loses more statuses than that many single reads can fetch.
  A page of statuses is claimed, stored and freed with one statement each, because a round trip to the database for each of 20 objects would take longer than GitHub's answer.
  The claim of a page takes only the object locks that are free and leaves the other receipts for later: a page that waited for one lock would hold the 19 others.
  It is written as if its lease had passed already, so a pass that a deploy cuts leaves claims that the next pass frees at once; the write that stores the answers ends the lease, and gives a status without an answer a full one.
  After a query fails, every status of the pass goes alone, because one status that GitHub cannot answer must not keep the other 19 from being read.
  Single reads cost a point each, so the database counts the passes of each installation that needed them, and at most four passes of one window may: a count in the process would start again at each deploy.
  The passes count in `github_send_allowances`, the table of Dispatch's other senders to GitHub, and until every process does so also in `ci_repair_passes`, because an older process beside this one counts only there.

- The loss recovery asks for all other lost objects by GitHub's lists of a commit (`internal/dispatch/cievents/repair_lists.go`), because a commit has tens of them and one page answers up to 100.
  `requestFor` in `repair_budget.go` decides which list goes out, and the model of the recovery's tests calls it too, so the tests judge the rule that the code follows.
  The page that a pass asks for is worked out from the ids that the record and the receipts hold, because GitHub names no page for an object: it lists check runs from the newest id and suites from the oldest.
  The runs of a commit are read before its check runs, because the list of check runs names no attempt, and a guess would store a job under the wrong one.
  So that list answers a job only where times prove attempt 1 (`firstAttempt`), and a job without that proof costs a request more.
  The process keeps the time at which a list of runs named attempt 1, because the jobs of 100 runs take more than one pass.
  Where a list or a query fails with the last request of a pass, the object that it went out for goes alone in the next pass, before that list goes out again: a pass that has one request would otherwise send the same list each time and answer nothing.
  The process keeps that object in memory, so after a restart the list can go out once more.
  An object that a list leaves out gives its claim back and goes alone at a later turn, so that a list of 100 that fails does not take 100 turns of its kind in a row, and one whose answer cannot be prepared keeps its claim: without that the next pass would ask for it again before all others.
  The jobs of one run come 30 to a page, because GitHub answered 2 of 16 pages of 100 with a 502, and the suites too, because a page of 100 comes near the client's largest answer.
  A pass publishes the stored answers of earlier passes in portions until none is left: with one portion a pass would store more answers than the next one publishes.
  A claim whose lease is over is given back with no look into the stream, because the answer and the end of its claim are stored in one transaction, before the answer is published.
  A search there would read the answers of the whole outage for each claim that a deploy cut.
  The receipts of several commits are read one commit after the other, because the oldest receipts of all of them together make PostgreSQL read every receipt that they owe: 0.5 seconds for 475 commits, and 6 milliseconds one after the other.
  A turn that its kind of object cannot use is lost, because a kind that kept its turns would take many requests in a row once it has something to send again.
  The byte limits of a pass count each message with its envelope and are checked before a request, so the last answer can go over them.
  The model counts a commit status with the most bytes of any other kind, because nobody has measured one.

- Each installation's repair is one loop that asks `nextRead` in `repair_budget.go` before each request whose turn it is (`internal/dispatch/cievents/repair_turns.go`).
  Its kinds of read take turns: with the objects that the record proves owed always first, those would take every request that a scarce limit leaves, and one lost object would wait for hours.
  `nextRead` has no database, so the model of the recovery's tests calls the same rule.
  The turns are stored in `ci_repair_turns`, because a pass that may send one request would otherwise always begin with the same kind.
  The heads of open pull requests go by their oldest receipt, whether it is read or not: by what is still owed, two heads would change places after each read, and both would be complete late.
  A question about a silent run goes last, because most of these runs still run, and there can be more of them than the repair may send requests.
  A pass asks the database for the place of each range once, after all loops, and not each loop for its own part: a loop knows only what it looked at, so the place could otherwise pass a receipt of another installation or of the other limit.
  That write and the one of the turns go through the fence of the lease (`duty.WriteFenced`), because a process that lost the lease could write its places over those of the next one.
  A request whose installation is not known yet takes a place of the hundred for every installation, because its answer can name any of them.
  GitHub names the reset of one counter a second apart across its answers.
  So `githubrate` keeps the largest count of each reset and leaves the grouping to its readers, because the order of arrival would otherwise decide a count.
  Nothing sets requests aside for a read's redirects, because the loop sends one read and waits for its end before it chooses the next.
  The pass looks up one repository that the App does not cover and then reads the App's own lists, because the lookups of 40 such repositories would take every place of the objects that the record proves owed in each pass, and those stay owed for good.

- The two limits in bytes of a pass count the answer of a lost object when `storeAnswers` has stored it, not when it is published.
  While publishes fail, nothing would count otherwise, and `ci_repair_outbox` would grow by a hundred requests' answers in each pass.
  `bus.Client.StoredEnvelopeBytes` gives the size of a message that is not yet published by the same rule as `StoredAck.Bytes`, with the storage id that the client gives it.

- The repair reads the view `ci_repair_needs` by changed commits (`internal/dispatch/cievents/repair_looks.go`), because the whole view takes more than a minute once the record is full.
  Whatever gives a commit a need raises its `generation` in the same transaction, and time alone only makes a need due, so a commit without a need stays without one until its generation, its repository's id, its place or the rules change.
  A renamed repository has a generation for each of its names and one for its id, and a message raises that of its own name and that of the id.
  `ci_evidence_repository_id` therefore looks for the id in the suites too: the first object under a new name can be a suite, and the commit keeps the former name in the scope.
  The place also decides which needs can stand at a commit, and a pull request that opens or closes moves no generation, so a look keeps the place in two columns.
  The needs 1 to 8 stand at the heads of pull requests alone (`askable`).
  Need 9 (an object of a quiet head) also stands at merge queue groups and at pushes to the default branch, and not at a commit that an open pull request has left behind (`quiet`).
  These commits stay in the scope for three days, longer than the 24 hours after which a need that was read gives up.
  The look reads the generation and the needs in one statement, so a write that comes in between leads to another look.
  Need 10 can stand at a commit outside the repair's scope and need 12 comes from a gap of the lane, so no commit's generation shows them, and a pass reads both for all commits.
  The hash of the rules follows the functions by name, because PostgreSQL records what a view calls and not what a function calls.
  It is read with a fixed `search_path`, because PostgreSQL leaves out the schemas in that path from the text of a view.
  The comparison is made whole in each pass: a search from the time of the last change would need a margin for transactions that commit late and a second source for commits that come into the scope without a write.
  A group whose read fails goes behind the others, or it would take the time of each pass.
  The first two groups are commits that no pass looked at, so that these wait neither for all changed commits nor for each other.
  A look by older rules counts as none there if nothing else asks for a new one: a change of the rules makes every look old, and by their times the commits that changed last would come last.

- The loss recovery takes each sequence from the stream that it belongs to (`internal/dispatch/cievents/repair_loss.go`).
  The two consumers of the webhook copies have one durable name on two streams, so each has its own row in `ci_event_positions`: one row would mix the sequences of both streams.
  The stream of the copies gives a read its boundary, and the answers go to the notification stream.
  A receipt that names no stream is older than the stream of the copies, and the intake accepts it only from the notification stream, so its sequence is one of that stream.
  An operator's gap is recorded before the purge and does not prove that the purge succeeded, so its range counts as lost only when all of it lies before the first message of the stream.
  The receipts count as covered up to the time that the broker gave with the end of their stream, because every receipt up to that end is committed: a later receipt does not move that time in the same pass.

- The CI repair stops at 55% of a GitHub limit, by the highest count that an answer named in the last 5 minutes (`internal/dispatch/cievents/repair_limits.go`).
  GitHub keeps two counters for one limit, and its answers, `GET /rate_limit` included, can name the lower one for many minutes, so the pass goes by the higher one although the newest answer named less.
  A count that is good for 1 minute alone would end whole passes for that reason, and the lost objects of a long outage would come late.
  An older count hides more of what other callers have sent since, and no stop can bound that, so the promise is about the count that is known and not about GitHub's own.
  A limit without such a count stops only its own reads, since the other limit's count says enough about the other reads.
  One failed `GET /rate_limit` is asked again only while a limit has no good count: one reading serves both limits, and a wait for a limit that has a count could only make it older.

- A review's decision reads a commit's CI record as of one moment, since results that are committed between two statements can hide a check that was pending all the time.
  Its transaction stays `READ COMMITTED`, because it waits for locks after that read and must then see what was committed meanwhile, so it reads with `cievents.ReadEvidence`, which is one statement.
  `cievents.ReadHeads` sends several, so it refuses a transaction that does not keep one snapshot.

- Dispatch's outbox writes a role's kept lane but runs no drain of it: the lane's cursor, its walk claims and the order of its copies stay the listener's, because two owners of them would drift apart.

- Dispatch keeps what GitHub says of a repository's names (`github_repository_observations`): each rename and transfer event, and the id that GitHub answers for each name that a project uses.
  `internal/dispatch/github` holds the write and the two reads of these rows, and delivery calls them.
  The reads say which names are one repository, before the check of what the reader may see.
  The delivery reconcile asks for 25 of those names a pass and starts again after the last one, because a name can pass to another repository.
  The rows are evidence alone: they give nobody access and choose no present name.
  They need a table of their own: `github_repository_visibility`, the nearest one, keeps a single id for each name and overwrites it.

- Which issues claim a pull request is kept with it in `pull_request_items`: each issue that links it, whose plan binds it to a task, that links an address which it cites, or that its own words name, whichever issue attribution chose.
  None of these asks for the repository of the issue's project, GitHub's id of it, or whether the pull request comes from a fork, as attribution does (`attributionHeld`): a claim can only hide a pull request, so a condition that drops one shows it to somebody who must not see it.
  Nothing answers from these rows yet.
  The first settled write of a pull request makes its item, and one stored before these tables gets its item from its next write.
  An item records every commit that is stored for its pull request when it is made, whichever write makes it, and each later write adds its own commit.
  Until there is an item, the triggers record a commit that a write replaces or deletes.
  The items and their commits stay after the live head is deleted.
  So neither can stand in the nearest table: a row of `pull_request_heads` goes with the live head, and `pull_request_former_heads` holds only the commits that pushes of the present open lifetime replaced.
  `pull_request_item_heads` is to replace `pull_request_former_heads`, whose commits it holds too.

- A pull request whose words were all read once keeps its last decision after a push or an edit until the new words are read, and its item names the commit that is owed (`own_words_owed_head`).
  The keys of its delivery row claim it too, but don't prove that every word was read.
  Until every word was read once, a pull request that an issue links, or whose plan binds it, counts as unread, also where its own words chose its issue.
  Its own words count only against a GitHub issue that it cites, and only once every word was read.
  Until then, a pull request that cites a GitHub issue which an issue links counts as unread too, also where its own words chose its issue.
  Until the head that stands was read whole, neither a push, nor another list of its commits, nor the deletion of a row takes back a key that the row stored.
  The item takes over such a key (`own_issue_keys`), and the whole read clears it there.
  It takes over in the same way the GitHub issues that a deleted delivery row cites, and what each read that is not whole names and cites (`own_issue_keys`, `own_cited_issues`).
  A read of every commit is whole, also one through a fork.
  The digest of a head that was read through a fork leaves out the title and the body, so it shows no change of them.
  A base branch that is reset gives a pull request more commits at the same head, and no field of the head shows that either.
  A read that is not whole therefore compares what the title and the body name and cite with the stored words, and looks for a key of a commit that they lack.
  Where it finds a difference, the item names the commit as owed (`keepReadWords`).
  `commitHead.whole` decides for each reader whether a list holds every commit: GitHub ends its own list at the newest 250 and a comparison after its last page, both without an error, and a comparison leaves out what the base already holds.
  An item keeps the keys that its words name and no issue has (`unfound_issue_keys`) and each GitHub issue that they cite (`cited_addresses`), because a new issue or link finds its pull requests by them.
  A cited issue is kept as its owner, name and number, so a link finds it in every form of its address, as a link to a pull request does.
  Their indexes hold hashes (`item_search_hashes`), because words can name a key or cite an address that is too long for an index entry.
  A moved issue finds the pull requests that name each issue of the moved subtree in the item, the head and the delivery row, through one index of hashes on each table.
  A project with a new default repository marks the delivery rows of the old and the new one that have an issue and no head row: only whether their own words chose that issue depends on it.
  The save of an issue or a link waits for these searches, so each takes an index, and no function keeps a plan from the time when there were few items.
  Stored claims without a mark count as the claims, so a release that raises `attributiontext.Version` marks every item in its migration.
  PL/pgSQL keeps the plan of a function's first call for the whole session, so the triggers compare the old and the new rows of a statement without a join: a nested loop that suits one row takes minutes for a thousand.

- Head writers take the shared repository lock before pull-request and owner locks, so a default-branch correction can take it exclusively before acquiring event owners.

- Every write of a pull request's head, delivery row or item takes the advisory lock of that pull request under the repository's name as it is spelled, in lower case (`store.PullRequestHeadLockOf`).
  The writes that change only when something was read or is read again, or why it cannot be read, take none.
  The item has that name with one trailing `.git` taken off, once.
  The write settles its item in the same transaction only where it holds the lock of the item's own name.
  A write under another spelling, or without the lock, as of a link, an issue or a server of the release before, leaves a mark in `pull_request_item_claim_marks`, and a `worker` settles it.
  `pull_request_moves_owed`, the nearest table, says only that a pull request is owed, while a mark also keeps what a deleted row named.
  A transaction that locks head rows and their item takes the heads first, in the order of their names, and a write under another spelling locks no head but its own.
  While something is hidden from somebody, a request that left a mark through the request pool settles it after its commit, for at most 2 seconds.
  No server opens that pool yet, so a `worker` settles every mark.
  The trigger names the writer in a notice to its connection, so a transaction that left no mark asks nothing more.

- A write that changes stored runs or deliveries locks their heads, their items, their runs and then the stored deliveries, in that order, before the lock of the delivery change log.
  Rows of one kind go in the order of their repositories' names by their bytes (`collate "C"`), in the settlement too, since two statements in two orders deadlock over the two spellings of one pull request.
  A transaction that writes several pull requests, as the credit pass and the save of a task plan do, takes the advisory locks of all of them first, and every other writer of stored deliveries holds one pull request alone.
  The event of a deploy is appended before those rows are locked, so its writer takes the lock of the issue's owner first, as a write of a head does: without it, one could hold the issue and the other the head.
  The credit pass notes its check of a row that it does not change after every other write, when it holds the lock of the change log, so it passes by a row that another transaction holds, and a later pass takes that row.

- The settlement and the insert of an issue or a link take an advisory lock on each key or address that they share (`store/row_security_value_locks.go`), so the later of the two sees the other's row.
  All keys share 1,024 of these locks, and all addresses another 1,024, because one pull request can name any number of them and the locks of every session of the server stand in one table of a fixed size.
  So a new issue whose key an open head write names waits for that write, and now and then one waits for a write that does not concern it.
  Each save of an issue or a link asks for a limit in its own transaction (`store.LimitSaveLocks`): a statement of it waits for at most 2 seconds, then the save writes nothing, takes no number and answers `503 TRANSACTION_TIMEOUT`.
  The triggers set no limit themselves, because a server of the release before answers an error of a limit with a 500: its saves wait as they do for every other lock.
  So each writer that holds these locks has an end: a background step keeps them for 5 seconds at most, and in every other transaction a statement ends after 30 seconds and a pause between two after 15.
  A wait through `store.ExecLockWait` or a `store.LockBatch` lifts the limit of 30 seconds, so no statement that waits for these locks goes through them.
  Every writer takes the locks on issue keys before those on addresses, each kind in the order of `store.ValueLockKey`.
  Every transaction that settles takes the locks of all its settlements before its first write of a head or of a stored delivery, whatever it names: a `worker` in the settlement of its one item, and every other one through `lock_unfound_item_sources`.
  Its first settlement can take an address and a later one show a key, and a write of a stored delivery holds the lock of the delivery change log before it settles, so without that rule a new issue with a link could wait in a circle with it.
  It names the words that it is about to store, which no row holds yet, and the keys that the claims leave out while the head counts as read whole, because its write can end that.
  It also takes the locks on the keys among those words that the item stores already, because the write of a head can take a key away with the title and bring it back with the body, after an address.
  It takes these locks after those of its pull requests and event owners.
  A write that stores a head first ends the holds of the head's commits (`commit_pull_reads`), which two pull requests can share.
  The insert of links takes its locks once every row of the statement is in, so the order in which a server stores them makes no difference.
  The credit pass commits after every 25 stored rows that it credits anew (`attributionMovesTogether`), and after at most 100 rows (`attributionPortion`), so that no save waits for a whole pass.
  Where it gives way to a writer that holds one of its locks, it takes the rest of those 100 rows one by one.
  Before locking those rows, a finalizing head write or stored-credit pass locks every event owner it predicts, including dependents notified by a protected or joined merge.
  An observed-word write uses that complete prepared set after locking its rows and takes no new owner there.
  If the final event set needs another owner, a head write or stored-credit pass rolls back and tries again with the larger set, for at most three attempts.
  None of those paths acquires another event owner while holding its rows.

- `DISPATCH_SESSION_COPY_FORM=on` moves every copy that Dispatch addresses to one session from the session's agent subject onto Dispatch's own form, `notifications.dispatch.agent.<project>.<sid>`; unset, the default, moves none.
  One function chooses the stored subject and envelope topic for every writer (`contracts.DispatchSessionCopyNames`).
  Dispatch's outbox, role forwards and queued messages call it through `subjectnames.SessionCopyForm`, and the listener calls it through `placeSessionCopy` for each send.
  Dispatch's Envoy client applies `SendProject` to each send, so an event with no project names `_` while the form is on and every send leaves the project out while it is off.
  `envoy.Direct` stores each send on the form, whatever the setting says.
  The project is the event's own, never the session's.
  The copy's message id and its order stay those of the session's agent subject, so a copy sent again after the switch turned either way is stored once.
  A session whose id the form cannot name keeps its agent subject, with a WARN line that names the event.
  Turn it on for a stack only once every listener there reads the project addresses in its hand-over and takeover passes and rules on a session with no record, since a session that is gone would otherwise lose the copies on the form.

- Which `before_merge` checks of an issue apply to a pull request is one function, `internal/dispatch/checkapply`'s `ChecksForPR`, which the results read, the check states settler and the merge bot's gate call.
  A check that names branches applies to the pull requests on them, and one that names none to the pull requests on branches no check names.
  The settler publishes the applicable check IDs for each pull at its current and retained heads, with its branch and the selected Verification version.
  A generated merger, tester judgment and repair use that scope, not the union of checks at a shared commit.
  Missing or stale scope holds a merge.
  An explicitly empty scope adds no check gate.
  Each of these writes leaves a database mark until a publisher records the new scope:
  a pull request's head, its former heads while it is open, its fork claim and window fact, a merge-window repository, an issue's link to a pull request, an issue's repository, parent or project, a project's default repository or approval requirement, a new Verification version, and an approval decision on a Verification document.
  A writer that only updates verdicts cannot clear that mark, and an older publisher that does not record scope cannot clear it either.

- A check state is published from an answer, never from a failure to get one.
  When a read of CI returns an error, the settler keeps the last published state and tries again, since publishing `unknown` and then the same state again floods every reader of the event log.
  When that read succeeds again and the state is the one last published, no event follows, so the web app reads a results answer that holds `ci_unread` again on a timer.
  A CI record that is missing or overflowed is an answer, and its `unknown` is published.

- A CI fact at a pull request's head marks its issues owed with `check_states_owed.ci` true, and every other write leaves that column false.
  Where every due mark of an issue is such a mark and none of its `before_merge` checks rests on CI, the settler deletes the marks and settles nothing, since no state of the issue can have changed; one statement does that for all such issues of a pass.
  It drops them before it lists the issues it settles, because a pass settles a limited number of issues, and the dropped ones must not take those places.
  It knows that no check rests on CI from its own last settle of the issue, and only while the same version of the same document stands, approved or not as before, so a new version, an approval, another document and a restart each bring a whole settle first.
  Where no approved version stands, an edit that is stored does too.
  There a settle reads the live text, so the settler remembers this only if the stored version names no CI check either: when somebody takes an edit back, the text is the stored version again and no mark follows.
  If that version can't be read, the settle still stands, and the settler only remembers nothing.
  An issue with a task workflow is always settled whole, because its joined merges and its reviews read CI whatever its checks rest on.
  A write that changes anything else a check state is computed from calls `check_states_owe`: under a CI mark, the published state could stay as it was.

- The check states settler commits a settle in transactions of at most 50 events, since the live stream and the other readers that read up to the safe horizon wait for the oldest open event write.
  A change that no event tells, such as the version of the Verification that a head's set names, counts too: without a task workflow, a transaction also ends between two heads once it stored 500 such rows, since one that always needed longer than a step may keep its issue would never be stored.
  With a task workflow, such rows end no transaction: a pass can stop counting between two transactions of a settle, and a task that runs on that pass would be told that it was lost.
  Each transaction begins under the fence of the settler's lease and then takes the issue's owner lock, so a settler that takes the lease later waits at the lease's row for that commit before it reads what is published.
  Without a task workflow, a transaction ends only where another event follows or between two heads, so a head's set commits with the head's last event, and a settle that starts again publishes nothing more for that head.
  After each transaction the stored rows say what readers were last told, since a settle publishes only what differs from them, whatever changed after an earlier one stopped.
  So a transaction that ends inside a head whose list of checks changed, or was in no event yet, also stores the list that its events named, and storing a head's list deletes the rows of the checks that it does not name.
  Every transaction but the last leaves the issue's Verification stamp different from its serial, so a settle that stopped is owed whatever had owed it.
  Only the last transaction deletes the issue's `check_states_owed` marks and clears the issue's own owed stamps, since a settle that starts again reads from those what is still to do.
  Without a task workflow, only it deletes the rows of heads that left the issue.

- On an issue with a task workflow, only the last transaction of a settle decides tasks and reviews, since a decision can rest on every head of the issue.
  It decides what rests on the heads that the settle told, or on every head where the issue's stamp was behind its serial, as after a settle that stopped.
  The changed states of one head commit together, so no task reads a head that is told in part.
  So a transaction holds more than 50 events only where one head has more, or where the notices, the decisions or the GitHub readiness wakes need more room than was kept for them.
  Each earlier transaction sends the notices that its own states cause, against the tasks as they stood when it began, so a settle that stops loses none.
  A protected delivery's tests stand on the rows of their merged head only while a scope mark does, and after that on the evidence that was saved.
  So the first transaction deletes the scope marks, saves that evidence and deletes the rows of heads that left, all together.
  With the marks gone, a head that is still to be told under the new scope is one whose set has no Verification stamp, so a settle that starts again tells those heads and no other.

- Dispatch delivers and retries a comment's mentions, role mentions included, so a sender adds no liveness check or relay.
  The listener client asks each relay whether its send limit has passed after authorization before every HTTP try; the relay judges the limit on the clock that set it.
  A try stopped there follows the unsent-delivery cleanup; a request already started keeps its answer window, since ending it early would leave delivery uncertain.
  Calls that carry no send limit keep the client's ordinary request window.

- Each Dispatch event type has one Go payload type, which its writers and its readers share.
  An append takes a value of a payload type that is declared for the event's type, so no writer stores a member that the type does not name.
  Go code that uses a member of a payload reads it from that type, both for an event it has just written and for one it reads back from the database.
  Only the code that adds, replaces or withholds members of what a reader gets works on the stored JSON, which stays the form that is published: a member that this build does not know still reaches its readers.
  One rule works the other way: a reader who may not see the issue that recorded a check's result gets only the members of its event that the rule names (`contracts.HideDispatchResult`).
  `envoy-dispatch issue-records` names no such reader, so it applies the rule to each `result.superseded` as long as it leaves any private project out.
  A payload that does not decode into its type is logged with the event's id and type and is published to those who follow its owner, with the same members withheld as from any other.
  From a payload that does not decode, code may read a member of the stored JSON by its name only to add, replace or withhold what it adds, replaces or withholds of one that decodes.
  A notifying event of a type that this build does not declare, as a newer build writes during a deploy, also goes to its owner's route.
  An event whose payload does not decode is never read as an event with empty members, because a missing recipient or author would then look like an event that names none.
  It is quiet only where each event of its type is, since a session that should have woken would otherwise hear nothing of it.
  An event whose recipients were recorded at its commit goes to those who follow its owner and to those recipients, and not to the present route, whether or not this build decodes its payload.

- The outbox sends one owner's consecutive plain publishes to one destination (its topic family, a session, or an issue that a change of the owner wakes) as one JetStream fast batch with gaps refused, up to `DISPATCH_OUTBOX_LANE_WINDOW` sends (200 by default), so a commit of many events costs a few round trips for each destination, not one per event.
  A role forward, a delivery intent and a session's copy of a comment that is decided behind a mention go one at a time.
  A session's copy or a wake enters a batch only once the topic publish of the owner's event before it is settled for good: stored, refused by NATS for good, or not made at all.
  The stream stores a batch in its order and never past a missing or refused message, and each of these lines of sends has one batch in flight: the rest of a stopped batch goes again one at a time in the same pass, before the line's next batch, so a failed send keeps the owner's order.
  A run of fewer than three sends goes one at a time, since a batch costs two round trips.
  A batch waits for the answer to its first message, and for its commit's, as a single send does: 5 s at most, and the pass's stop or a lost connection ends either wait.
  The hold's deadline ends the first wait alone: once the commit is out, its answer can still say what the stream stored.
  A send that meets the deadline leaves only the pass's last record unwritten: an owner whose sends NATS has all answered can still be recorded by itself, before that send or after it, and what the other owners' sends came to stays unrecorded.
  Each end still waits for nats.go's connection lock, which a reconnect can hold through a dial and a handshake of up to 5 s each.
  orbit.go takes no context for the first wait and allows no second caller beside it, so a batch that gave that wait up is closed only once orbit.go's own wait has ended, 6 s after the message at most.

- The outbox sends a batch only to nats-server 2.14 or later on a stream that allows fast batches, and one send at a time otherwise.
  While a batch can still write, its connection takes no server before 2.14, which a reconnect could else reach and which would store the batch's next message as a plain one, past those that were lost.
  That guard reads the version from the first line that a server sends, so meanwhile it also refuses a hub that sends TLS first or that Dispatch reaches by WebSocket, whatever its version; the batch ends with the connection it lost, so a later attempt takes that hub.
  The guard does not cover a stream whose leader is an older server than the one that Dispatch is connected to.

- An event that may have been sent before goes by a single publish, never in a batch: on a stream with more than one copy a fast batch counts as stored a message whose earlier copy the stream has not committed yet, and if that copy is then lost the event is lost unseen.
  Such an event is each one whose id is no higher than the highest there is once this process has taken the publisher hold, and each one it has handed to NATS since and not yet recorded as published, which it keeps in memory (`internal/dispatch/outbox/prior_sends.go`).
  That highest id is read in a statement of its own once the take has committed, since the take can wait on the hold's row under a snapshot older than the last events its holder sent; a failed read ends the turn with nothing sent.
  The read of a batch's events and the record of what the batch came to compare the take beside the process: each take writes an id of its own to the hold's row (`duty.Hold.TakeID`), so a statement that the database runs late, after the same process has taken the hold again, finds another take.
  A batch's events are read only while the row records the turn's take and is live, so a process that was paused and wakes on a stopped clock reads no new event beside its successor; a read that finds another take ends the turn as a lost hold.
  Events it had read before the pause can still go out, which is why the record compares the take too.
  An event of which a fast batch's answer covered any subject is marked published, and that subject recorded as reached and as a delivery in the graph, only while the row still records the turn's take, since a later take may have sent the event again meanwhile; a single publish's answer is recorded whoever holds the hold.
  The record's transaction ends on the server at the record's own deadline (`transaction_timeout`), since a process that freezes with a part of the request sent would otherwise keep the batch's events locked while its connection stands, and its successor could record none of them.
  Neither `idle_in_transaction_session_timeout` nor `statement_timeout` ends it: a session that waits for the rest of a request is active and runs no statement.
  A send has one logical message id alone and in a batch: the bus makes it (`bus.StoredMsgID`) from the old form of its destination's name, which `storedCopy` (`internal/dispatch/outbox/batch.go`) alone decides, and not from the subject that the message is stored on.
  One function of the bus builds the message of both, so the storage id that it derives from that logical id is the same too, with a message-id key and without.
  So a resend is a repeat while the stream's 72-hour duplicate window (`contracts.DeliveryDuplicateWindow`) holds that id, also where the copies of a batch whose answer was lost go again alone.

- The outbox still names a session whose copy arrived when the turn's own record does not hold that copy: a send of the pass met the hold's deadline, the turn's take was gone, the record failed, or another process's record had published the event first.
  The process keeps such a copy in memory, and once it reads the copy's event as published it adds the session to the event's `published_destinations`, with the delivery in the graph (`internal/dispatch/outbox/late_copies.go`).
  For an event with no mark that is about a comment or whose words a person wrote, it also writes the session's row of `event_recipients` in the same transaction: a session's answers list a person's words that were sent to it from that row, and the row of a comment's event stays for good.
  It waits for that because no attempt sends a copy of a published event: a name added earlier could hold back the next holder's send of a copy that the stream then lost.
  It does this before each wait for the hold and after each scan of a turn that goes on, when no batch of its own runs.
  A process that stops or dies first names nobody, as one that dies between a single publish's answer and its record.
  An answer that comes after its pass has stopped is not read, so its copy is not kept: one batch that meets the hold's deadline stops the others in this way.
  A read of a session's answers with `after` can miss an item whose session was named late, and a full read lists it.
  On a stream with more than one copy, a late batch's answer can name a session whose copy the stream then lost.

- `internal/bus/orbit_v0_4_0.go` holds what the bus relies on inside orbit.go v0.4.0, which its API does not promise, so a new version of orbit.go is read against these points first.
  An error says whether its message went by how it is wrapped: only a subscription, the one before the first message or the one before a commit, gives nats.go's closed and draining errors bare.
  `AddMsg` holds the publisher's lock from before its subscription until its message is written or refused, so a stop can wait for that write and not for the answer.
  Its close, and the ping that it sends a third of `AckTimeout` into each wait but the first message's, are empty messages on the batch's first subject, which a server before 2.14 would store.
  So a batch that gave up its first wait writes nothing while orbit.go's own wait goes on, whatever server its connection has returned to.
  The bus closes a batch in this way only in the connection life that the batch began in, and in a later one ends it by a commit with an ended context on a subject of the JetStream API.

- The live view of an agent reads two sets of NATS servers where `DISPATCH_NATIVE_NATS_URLS` names the second.
  `agentstream.Pair` joins one connection to each set, and nothing else in Dispatch connects to the second.
  Each question and each `watch` goes to both sets, because Dispatch does not know which set an agent is on, and an agent can move from one to the other while its page is open.
  A session's subscriptions on a set stand before that set gets an order, so the view misses no frame that follows a replay.
  "Nobody serves this session" is the answer only when both sets give it; when one gives it and the other cannot be asked, the answer is that it is not known.
  When both sets fail, a deadline is reported before a set that was not reached, because the agent may have received the order.
  One reply subject is open on both sets until the question ends, because an agent answers over the connection it has at that moment, which can be the other set's.
  An interrupt ends at once at `stopped`, and waits one second for the other set after any other answer, because the connection that an agent left can still take the order and say nothing.
  That wait is left out where the other set is down or has already said that nobody is there.
  A view rests on the set that its agent spoke over last, and only the loss of that set ends it; a view that has heard nothing ends at the loss or the return of either set, so that its page asks again.
  A view also ends when its agent speaks over a set that was down since the view opened, because the frames sent there in that time are lost and the page needs a new replay.
  Each call to a set runs in a goroutine of its own, because nats.go holds a connection's lock while it dials, and a set that does not answer must not hold the other's view.
  Steps asks all the sessions that it may link at once, because a set that is connected but refuses Dispatch's orders holds each session that nobody serves until the limit they share, and a live agent that waited for its turn would be left out.
  Both connections are made in the background and retry a refused login for as long as Dispatch runs, so a set that is down or refuses Dispatch holds back neither the start nor the other set.

- The outbox sends on a NATS connection of its own.
  Only a process that runs the `worker` role opens it, so an inbox that the server refuses holds back no `api` or `rooms` process.
  With `ENVOY_MACHINE_ID` set, its replies come under `natsgrant.DispatchOutboxInbox`, outside `_INBOX.`, which only Dispatch's grant names: a fast batch takes any message on its inbox as the stream's answer, so no session may publish there.
  With the setting unset, its replies come under `_INBOX.`, where sessions publish, so it sends one publish at a time, and the bus refuses every batch of a reply path there; `outboxReplies` in `cmd/dispatch` decides the inbox and the window together.
  One type of `internal/bus`, `ReplyPath`, owns that connection, its inbox and the subscription that hears the stream's answers, and gives Dispatch named operations alone, never the connection or a subscription, so the outbox's sends and Dispatch's probes read one record of whether the server takes the inbox.
  The kept-lane, cursor, stream identity, role claim and holder reads that decide the outbox's sends use that connection too, so its loss or silence decides the publisher hold without depending on another connection.
  The controller-claims bucket watch only wakes the outbox and stays on the shared client, as do the API's role reads and the server's other work.
  It keeps the state of that subscription in each life of the connection, from a connect to the next disconnect (`ReplyPathState`), and, across lives, the last outcome that settled (`ReplyOutcome`) and whether any life was ever confirmed.
  The latest event decides, under the type's lock: a confirmation counts only for the send it answers and only while no refusal, resend or new life has come after that send, and an event of an earlier life or of a replaced connection changes nothing.
  nats.go reports a refusal with no subscription id, on one callback queue for each connection, so the type counts a refusal in the life whose callbacks it falls between.
  It knows a refusal by the subject the server's error names, never by the connection's last error, which a publish denial also sets.
  It confirms on a probe of the whole inbox, which a grant with no subscribe deny overlapping the inbox admits only where it admits every reply subscription the outbox's sends take, so such a grant narrower than the inbox fails at the probe and not at a later batch.
  nats-server 2.15.4 refuses a subscription for a subscribe deny only where the deny covers all of it, so a deny of part of the inbox passes the probe and can still refuse a reply subscription or drop the stream's answers: Dispatch's own grant (`natsgrant.Dispatch`) holds no subscribe deny, and a grant made by hand must hold none that overlaps the inbox.
  A refusal ends only with a new life: a server that withdraws the grant also drops nats.go's own reply subscriptions, which only a new life sends again.
  So once a probe shows that the grant admits the inbox again, the type ends the connection and connects again.
  It also does so about every 30 seconds while a refusal lasts, because a server that signs clients in through a callout fixes their rights at the sign-in: there a probe stays refused after the grant has the inbox, until the next sign-in.

- Every send on the outbox's reply path asks its fence, `Connected()`, immediately before its write, and the fence is open only while the subscription is `ReplyConfirmed` in a life still current, so a grant withdrawn during a scan stops that scan's later sends, and after a reconnect nothing goes until the new life is confirmed.
  Of the outbox's readings, the gating probes, `/healthz` and `/readyz`, use `Status()` alone to decide readiness.
  `/healthz` also reports, without deciding readiness from them, whether the outbox sends one publish at a time and whether it holds the publisher hold.
  A process whose inbox was confirmed once remains ready from the outbox's side; until then `RefusedOutcome` is not ready, whatever the current life, and with nothing settled `ReplyPending` is not ready and every other state is.
  So neither a NATS outage nor a grant withdrawn later takes a confirmed replica out of service: each reaches every replica at once, and probes that followed it would take the whole web app down for a fault that only the outbox has.
  A withdrawn grant shows instead in health's body and in one line at ERROR for each life's first refusal, whose words a deployment's alert matches.
  A replica started while NATS is down has nothing settled and serves, and once NATS returns it is not ready until its first confirmation.
  While NATS is up, a rollout whose grant does not admit the inbox keeps the earlier release where the deployment starts the new one first; during an outage a replica that cannot reach NATS has sent no subscription and serves, so the deploy order is the only guard then.
  Health's body reports the current life's state beside whether the connection is up, and neither decides a status once an outcome has settled.
  The one probe that restarts a process and reads the reply path is ECS's replacement of a task that fails its load balancer target group's check, on `aws:Dispatch` behind a `listener`; no other probe that restarts a process reads it.

- `GET /healthz` needs no credential, so of a failed read of GitHub it gives only the kind (`githubreads.Failure.Public`).
  The words of the failure can name an issue, a branch or a file of a private project, so the server logs them instead.

- Event delivery state lives in `event_delivery_state`, one row keyed by the immutable event id.
  Its only index is the primary key, so changing a delivery value can use a HOT update; an unchanged outcome writes no row.
  `event_delivery_queue` holds only outstanding events and their owner, feed lane, creation time and retry time.
  `event_delivery_publications` holds the publication keys of people's words for recipient catch-up and session-answer cursors.
  Readers use `event_delivery`, `event_delivery_outstanding` and `event_delivery_published`, which take every delivery value from those tables.
  Pending commands stay outside the queue, and so do events whose append writes them as published.
  The append writes state in its statement.
  Two triggers on `events` keep the queue in step: one queues a new event, and gives an event that the database writes itself its state, in that same transaction, and one reschedules an event whose payload, type, author, owner or time changes.
  Settlement locks its events in id order and then their state, and changes the state alone.
  One settlement writes every owner whose last answer is in by then, and the answers that arrive while it runs are taken before the next one.
  Its state, queue, recipient and graph changes share one SQL statement, so a failed settlement records none of them.
  A settlement that the database refuses for its data is written again owner by owner within the same time limit, so only the owner whose data is refused stays unrecorded; after any other failure every owner of it does.
  The events of an owner left unrecorded are sent again under the same message ids.
  Single acknowledgements and refusals can be recorded after a lost take; batched acknowledgements, scheduling and owed snapshots require the current take.
  A settlement accepts a late recipient row only while the event remains unpublished, so it cannot appear below the recipient catch-up cursor.
  The row of a session's late copy is the exception: `internal/dispatch/outbox/late_copies.go` writes it once the event is published.
  That write locks the events' state rows alone, in id order as a settlement does, names the session among the event's destinations, and schedules nothing again.

- The process that has the outbox's publisher hold computes the delivery order of each project and publishes it after the write that can move it has committed (`internal/dispatch/api/issues/rank_order.go`).
  A close, or any other write of an issue, therefore reads no order, and its time does not grow with the project.
  A write that changes an input of the order stages a row for each project whose order it can move, in `delivery_rank_order_wakes`, and its commit raises those projects' revisions, so two different orders never share a revision.
  It stages no project whose order holds none of the issues that it affects, because a new revision there would tell the project's readers that an issue hidden from them changed.
  It finds these projects with the rights of the tables' owner (`store.OwnerFindsMovedRankOrders`): with the writer's own rights it would pass over a project that the writer cannot see, and that project's order would stay old without an error.
  Of an issue's status the order sees only four groups, so a step within one group stages nothing (`deliveryrank.StatusMoves`), and an issue is judged by a blocker's close and parent alone, and with planned blocker delivery on by that blocker's own blockers too (`deliveryrank.AffectedProjects`): a change of what `rankInputs` reads is a change of those two functions and of the writes that stage.
  With planned blocker delivery on, the triggers on pull requests, workflow tasks and the other inputs of that delivery stage projects too (`delivery_rank_queue_inputs`).
  They find them with the database's `delivery_rank_order_projects`, which leaves out no project whose order cannot move, so such a project can get an event for an order that did not change.
  A change of what `rankInputs` reads is a change of that function too.
  The publisher reads the order in a snapshot without the project's lock, so no write waits for it, and then deletes only the rows that the snapshot held.
  It stores an order only where those rows still waited, since a server of an earlier build that took them read the order later, and only above the revision of the last published one.
  An order that was read before a reread is not stored after it either: after a reread the daemon takes any order, and nothing later would correct an old one.
  It never compares the keys: an order can go away and come back, and a daemon that read it in between needs the event.
  It takes the project's lock and the row in `projects` in its opening, so a save of the project never waits behind a publisher that waits for that row.

- The counts of what the outbox owes by destination come from the resolution its batches send by, never from a second rule or from `owed_keys`, which can be older than a change of a dependency, of a role's holder or of the recipients of an unmarked event (`internal/dispatch/outbox/owed.go`).
  The count and the read of the oldest item list owed events from `event_delivery_outstanding`, as the publisher does, and take their delivery values from `event_delivery`.
  The publisher hold's holder makes that read beside its sends, in one read-only snapshot under one deadline, and a scrape of `/metrics` reads only its last answer.
  A read that cannot name what every event owes publishes no count at all, since a partial count reads as a smaller backlog.
  It reads the role claim first for a simple forward written by a session, and the holder's session only when that claim names the author.
  A comment's copy that waits behind its own mentions and a role no claim can name need full resolution.
  It makes no text, so an event that has no message on its own subject while a project is private counts there until the event is through.
  A role bucket that does not answer hides every count while an unsent event needs it, and none otherwise.
  A claim read that the bus refuses leaves the role forward and a copy waiting on a pending role mention owed, as it does for the publisher.
  A complete count omits string bodies only in its own event-row projection and builds validated routing metadata through the publisher's shared envelope helper; published payloads and the ordered oldest-item read retain every body.
  That projection loads each stored payload once, by an empty-path extraction inside the row's one-row lateral read, since each JSON operator on the stored column would load a large body again.
  Selected-plan dependents are read by page through the same plan decoder and newest-plan comparison that scalar callers use.
  The count reads its events by pages of 1,000, resolves each role once in a read, and asks at most sixteen role holders at once.
  A read of the count gets 12 s, and the next starts 5 s after it ends.
  A sample is dated at its read's start and served until the next read ends, so two reads and the 5 s between them must take less than the 30 s after which it counts as missing.

- The oldest-item sampler uses that same resolver, with the role windows captured from the running product in the rig's existing configuration record.
  It refuses a missing captured value, an invalid duration or a different product commit before opening credentials.
  Each private JSONL reading includes `read_duration_seconds` for `total`, `postgres`, `role_claim` and `session`, including failed reads.
  Total time includes connection acquisition and snapshot cleanup; PostgreSQL time covers query calls and row consumption but excludes pool acquisition and the independent cleanup context.
  The role and session phases sum their calls, so calls made in parallel can sum to more than total elapsed time.

- The gates that a request meets in front of its handler, and the judges that say whether a caller would pass them, come from one ordered table, and a gate and its judge ask one predicate.
  So `GET /api/v2/issues/{key}/tree?view=conversation` says what its caller may write without making the write (`layersAdmit`).
  Some gates that can refuse a write have no judge (`JudgesNothing`): the fence of a Legion daemon, the check that the caller's login and credential still stand, a going run's bounds and the claim of an `Idempotency-Key`.
  So a caller whom every judge lets through can still be refused when it makes the write.
  The judges run in the read's own read-only transaction and write nothing; a rule that only a write's handler asks is not in their answer.
  `JudgeCallerRule` judges the kinds of caller rule that such a write declares, and fails for any other kind until it judges that kind too.

- A caller-introspection declaration admits limited credentials, including deploys-only tokens, through the route and signed-in-person gates without granting another write.
  Deploy recorder grants still bind its verified service and session to a repository/program pair, with a refusal distinct from route admission.

- Dispatch writes the `controller.feed` events itself, in a trigger on `events` that runs at commit as the table's owner.
  A write gives one feed to each project it touches whose controller a daemon has published: an issue created or closed, a change of an issue's own or inherited priority or of the priorities it serves, and a rename, move or deletion of a priority that an open issue serves.
  An issue below that already serves the priority some other way does not count as touched.
  A feed names only its own project's issues, and names the writer of another project's issue as the feed's system actor.
  A feed names no strategic priority, whoever gets it: for a change of one, or of those that an issue serves, it names the issues of its project that the change touches, and in the project of the changed issue that issue alone.
  It names the 20 with the lowest numbers and says how many more there are, and the controller reads the priorities from Dispatch.
  The trigger runs at commit so that every event and row of the write is in place, and as the owner so that a feed reaches a project the writer cannot read.
  A feed records its recipient, the project's controller role, exactly where the event that caused it recorded its own (`event_recipients_written`): the database cannot see the server's setting, and the cause's mark tells what its writer did.
  A second trigger takes the rows of the projects a feed may number when the event is appended, in key order, so the feed's commit does not wait, under the advisory lock of `priority_members`, for a project row that a create holds.
  A write that changes no priority, a description or owner edit of a priority, a title or rank write that keeps the value, and the copies a priority write leaves on the issues below it give no feed of their own.
  No writer can hand the broker an event that a trigger stored, so the process that committed the write looks its feeds up after the commit, in the background, to count them among its committed events.
  The lookup runs only for an event that meets the trigger's condition, no request waits for it, and a process that relays the event counts nothing.
  The caller that turns the count on owns the lookup and stops it before the pool closes.
  Shutdown stops it once the API's background work has ended, and a feed not counted by then stays uncounted.

- Dispatch sends each `controller.feed` copy only to the project's controller role.
  It publishes no copy on an owner topic, issue route or follower's subject.
  The event log (`GET /api/v1/events/log`, `GET /api/v2/events`) and the events view of `GET /ws/live` leave out every copy, for every reader; a replay sends none and counts none toward its bounds.
  A feed waits in Dispatch's outbox for a live holder, without taking a copy on the role's expiring kept lane.
  Each project's feeds use an outbox owner key apart from its ordinary events, so a vacancy cannot hold up those events.
  A new claim wakes that project's pending feeds; the outbox's ordinary retries still run if the claim wake is missed.
  An unread takeover copy that the listener reports expired waits in Dispatch under its takeover key, not a second expiring keep.

- Dispatch interprets the daemon's queued notices at a dedicated authenticated route, using the same source-party recognizer that the public `dispatchbody` package exposes to the daemon for acceptance.
  Raw input meets ordinary item and canonical request bounds before the receiver adds escapes and an optional bounded artifact-refusal sentence.
  Generated source uses the ordinary comment transaction and is checked for delivering parties and decision blocks before any write.
  The escapes and the refusal sentence come after the raw text is checked, so a stored notice can exceed the ordinary block count and block size, and no reader of a stored comment may rest on either.
  An edit of a stored notice keeps the ordinary limits of every comment, so its author can shorten or delete one that exceeds them.
  The route's caller rule and the project check admit only the daemon of the issue's project, before the request key is claimed: keys belong to a person, and the daemon's token names one, so a check in the handler would answer that person's other sessions from the kept answer.

- An ask waits on its explicit recipient, else its issue's assignee, else the project's default assignee, until someone hands it to another person.

- Ending a session's subscription to an issue or a document belongs to the session's own program, which can register a topic again from its own list whatever the listener's record says.
  So Dispatch's removal of a subscriber is a request: it commits one `subscription.remove_requested` event, and only then takes the topics out of the listener's record, a change whose failure leaves the request standing.
  It leaves the record alone where the request is reported by then, since the program can have followed the topic again.
  A change that is already on its way to the listener can still take such a new follow out of the record: the program puts it back with its next heartbeat, at most 90 seconds later, and most messages published in between do not reach it.
  A request has no time limit, and only the program's report ends it, a `subscription.removed` event with `reported: true`; no page or route says "unsubscribed" before that.
  The events are the only record of a request: no table, setting or sweep holds a second copy, and `UnsubscribeRequests` (`internal/dispatch/api/core/unsubscribe_requests.go`) is the one definition of an open request, which the list, the removal, the program's question and its report all use.
  The lists hold only the sessions that their reader may see, by the rule of the agents list, and the removal answers for any other as for one that follows nothing (`internal/dispatch/api/core/conversationkit/subscribers.go`).
  The removal asks the listener first and its caller's sight after that, so that a failure of the listener looks the same for a hidden and an unknown id.
  A person's own agent is no exception while it works in a project that the person may not see, as in the agents list; the agent's program can still end its subscriptions, since its own open requests and their report go by the agent's own credential.

- A Dispatch process whose roles include `worker` runs the push sender, under one renewable hold, woken by event commits and a timer.
  It records waiting asks and their deliveries together, then reads what waits for the person again before sending to a device.
  The message is made from that second read alone, its title, question, count and waiting list, so it tells nothing of an ask that the person can no longer see.
  It claims a delivery in one transaction, calls the push service with no transaction open, and records the outcome in another only while its claim stands.
  A sign-out never waits on the push service.
  When the push service accepts a message and the process stops, loses its hold or gets no answer before it commits the send, the message can be sent again.
  First-device enrollment records the asks already waiting on that person without sending them.
  Enrollment and the sender's comparison take the same transaction lock, so asks that begin waiting after enrollment are not mistaken for that baseline.
  The notification's data carries the waiting list and its read timestamp, so the worker can use them whether a browser delivers raw push data or a proposed notification.
  A delayed push never closes or replaces a newer notification.
  The worker silently re-shows the newer one when the tags match.

- While its verify loop runs, a Dispatch process keeps one watch of the listener's verify requests and a separate one of its read requests, and every CI writer that the process binds shares both.
  The verify watch owns the read watch's lifetime, not its copy or repair state.
  Read listings bind their newest-acknowledged-revision barrier to the watch's captured storage incarnation and confirm live storage before waiting for that revision, so a replaced stream's repeated revisions cannot certify an old copy.
  Where the stream's leader lists that newest entry and cannot read it, a listing answers the following watch's copy and a WARN says that the entry may be missing from it, since a failed barrier would answer none of the open requests.
  Callers share one bounded process-owned repair across listing deadlines; shutdown cancels and joins it.
  Same-stream listings follow writes without walking the bucket again.
  A restart rebuilds these copies from NATS; they own no request or lease.
  Request cleanup preserves that identity too: verify requests carry their stream, claim, episode and revision through the storage delete and local removal; read requests carry their revision and server-created timestamp through the delete.
  Local verify cleanup evicts only from a following copy, because an unfinished replacement refill can still mix entries from two stream incarnations.
  Queue placement is refreshed from the leader under the current verify lease within one shared bound; process-local successful-refresh order preserves tail progress without treating elapsed cache age as proof that another holder wrote no hold.
  A record that the leader lists and cannot read keeps its known place and is passed over, since it stays first in that order and would otherwise end each refresh.
  Placement refresh and fenced read listing run together with independent bounds and errors, and both join before admission or lease release.
  A process whose attempts mostly fail leaves the verify lease free for a healthy peer to take, even when the failed pass ends before its admission bound.
  No-read cleanup and shared rate-limit refusals establish no health of that process's GitHub path.
  Leader-entry comparisons precede revision-CAS deletes, which do not atomically guard against a stream replacement between comparison and write.
  A head's read observations keep their individual ordering against webhooks even when suites and statuses share a compare-and-swap; where that group is too large to store, the same write keeps the items that still fit, suites before statuses, and marks the record overflowed where a suite is refused for its size.
  After a won write of a head's record, the listener's store records its next observations of that head only after a gap of three times the length of the won try, at most half a write's retry budget.
  A try wins only where no other writer puts the record between its read and its put, so a listener that wrote again at once would leave a writer with a longer try no turn, and the deliveries of that one would fail.
  The gap ends early enough to leave the oldest delivery that waits a whole retry budget.
  A write that gives up fails only the delivery that leads it, and the next write takes the others while their own time lasts: as a write ends with its leader's time, the oldest with a whole retry budget left leads, or else the one with the most time.
  Dispatch's store leaves no gap: it writes a head's record a few times and ends, and each gap would lengthen a verify read, of which a burst has to end within ten minutes.
  The listener folds the repair answers of one pull commit by commit, so that it decodes the records of one commit at a time, and those of one commit side by side, so that they share a write.
  One after another, each would wait out the gap of the one before it, and the pull could outlast the durable's acknowledgement wait.
  Answers for one object keep their order, because the later one can be the one that counts.

- Where `DISPATCH_CLICKHOUSE_URL` is set, each Dispatch process whose roles include `worker` applies Legion's event store schema to that ClickHouse at boot (`internal/dispatch/telemetry`, whose `REFERENCE.md` lists each table), in the background and under a Postgres advisory key of its own, so a ClickHouse that is down holds neither the boot nor the Postgres migrations.
  Only `worker` needs the schema login and writes migration versions and each project's visibility, which the public views use to hide private projects' rows.
  It writes that visibility from its start and does not wait for the migrations: a migration can wait without end for a replica that does not answer, and a private project's new repository would stay readable for that time.
  On a store that holds no snapshot of the projects yet, it does wait for them: the first snapshot opens the public views, and an earlier form of a view can show a private repository's rows.
  An `api` process reads the store's views with the URL and read login alone, without a schema login.
  For a private project's Legion board it asks the store for nothing: the store is not promised a private project's events, and a stage whose end is missing there counts as open.
  A public project's board can hold a card of a private project: it asks for nothing about that card, shows no time for it, and says so in its telemetry note.
  While a project is private, the note of a failed read gives the store's own words only to a reader who sees every project.
  A time that the store's answer leaves out is null on the board, never 0.
  Every other row is the reader's: Redpanda Connect, on the configuration the schema ships, reads the owners' subjects of the bus through a JetStream durable for each stream, and the typed tables keep one row for each event under its owner's id, because the bus delivers at least once.
  The schema is the repository's, forward only, applied once per version, and records each version in `events.legion_schema_versions`.
  Its client opens a new connection for each statement.
  ClickHouse stops reading a connection that rests for its keep-alive limit, and the close does not reach the client while a child process of the server still holds the socket, so a statement on a kept connection can wait until the client's own limit of six minutes.
  A shorter idle limit in the client does not prevent that, because the server's clock starts before the client has read the answer.
  ClickHouse answers a statement before it logs the statement's end and takes it off `system.processes`, so the next statement, on its new connection, can find the one before it still running.
  A reader of `system.processes` or `system.query_log` therefore waits until that statement has left: `endEarlierStatements` in `cmd/event-jobs` reads again after its kill, and the tests flush the logs through `telemetrytest.Store.FlushLogs`.
  Before the first restore, the launcher reads the ClickHouse executable in 16 parts at once.
  On a busy disk, a server that reads the executable one page at a time for its integrity check can spend most of the test waiting for it.
  The server still checks its executable, and the read and restore count against the test's time limit.

- `legion_reads` holds each read of a project's Legion daemon: a whole read, or one batch of state events, which names in `projects` the projects of the issues that it is about.
  A whole read counts for every reader.
  A batch counts for a reader who sees each project that it names.
  A batch without `projects` says nothing about its issues, so only a reader who sees every project gets its time.
  `readDaemonRead` finds a reader's newest read by these rules, and `PruneReads` keeps each reader's newest one by the same rules, so the two change together, or a reader loses the time of the last read.

- Dispatch's daemon-state transport is generated from the daemon's exported JSON Schemas; the fields it takes are listed in `packages/contracts/scripts/gen-go-daemon-state.ts`, and observations retain their own conversions.
  Frozen producer fixtures are checked strictly for drift, while live decoding accepts additive members and unknown event kinds.

- A check-in (`internal/dispatch/checkins`) makes its own prompt due to one agent session in one comment thread of an issue, once in each interval it names, after a person turns it on for that thread; nothing turns one on by itself.
  An issue has at most one check-in that is not removed (`check_ins_one_per_issue`).
  The check-in is a part of its issue: any reader of the issue reads it with `GET /api/v2/issues/{key}?include=check_in`, and a person turns it on, changes it and removes it with the member `check_in` of `PATCH /api/v2/issues/{key}`.
  That PATCH picks the write, and with it who may make it, by the body's top-level members, so `check_in` goes alone in the body, with `actor` at most.
  A move to another thread of the issue removes the old check-in and starts a new one in one write, so the old thread's reminders count for no silence in the new one.
  A thread whose first comment is deleted takes no answer, so it takes no check-in, and the delete of that comment removes the check-in of its thread in the same write.
  An older server deletes the comment and leaves the check-in, so after the next upgrade a thread deleted during a rollback keeps its check-in in the state it had, active or paused, until its owner removes it.
  The session reads its check-ins with the filter of the issue list (`GET /api/v2/issues?check_in=<session_id>&include=check_in`) or at `GET /api/v2/agents/{session_id}/check-ins`, and it records each due reminder (`POST /api/v2/issues/{key}/check-in/reminders` with its `check_in_id`).
  The record starts the next interval.
  The list shows only the issues that its caller may read, so any reader may use the filter, and the session must be able to read the issue to record its reminder.
  The filter refuses `changed_after`: an issue whose check-in goes to another session leaves the filter, which such a list never says, and a reminder appends no event of the issue.
  The `pi-envoy` plugin uses `GET /api/v2/agents/{session_id}/check-ins` and the reminder record in the Oh My Pi terminal session that the check-in names.
  Dispatch composes the whole text that the agent gets (`checkins.Message`) and gives it in the record's answer as `reminder.message`, for the session's client to give the agent unchanged, so a change of that text needs no client release.
  Any reader of the issue can read the newest 200 reminders with `GET /api/v2/issues/{key}?include=check_in_reminders`, where each reminder's `text` holds the person's prompt.
  The record runs under the issue's lock and the check-in's row lock, so a second record at one due time reads the first one's interval and is early.
  A reminder writes no comment and no `user_threads` row, so the owner's thread keeps the unread state it had, also a thread that was already unread, and `check_in.reminded` reaches no subscriber.
  `check_in.reminded` is a record of the issue that no issue owns, as `step.recorded` is: its `issue_key` is null and `payload.issue` names the issue, whose project decides who reads it, so a reminder moves no unread mark and neither the issue's `last_seq` nor its update time.
  A takeover of the issue's claim from one session to another moves its check-in to the new session where the check-in names the session that lost the claim (`checkins.Reassign`), and a reopen starts a new interval for an active check-in only (`checkins.RestartOnReopen`), since a paused one starts its interval when it resumes.
  Where the check-in's owner is a limited member and no login of the new session ever named the issue's project, the takeover removes the check-in instead (`access.PersonReachesSessionSQL`, which the claim's route hands to `checkins.Reassign`, because `checkins` stands below `access`).
  A change of a check-in (`check_in.changed`) is quiet: it passes no Notify gate and goes on no subject of the issue, so the issue's route, claimant and subscribers do not get it.
  The outbox sends it as a direct copy to the session that the check-in names and to the session that it named before, whoever made the change, and the session's plugin starts no turn for it.

- The text of a reminder (`checkins.Message`) carries the report's form, with a line for each task under way as the report form reads them and each reply of the owner in the thread that nobody answered (`checkins.OpenQuestions`), so an agent whose CLI has no `dispatch check-in` fills the same form in a reply.
  The reminder route reads the tasks before its transaction, since a request holds one connection of the pool at a time.
  A stored prompt equal to `checkins.DefaultPrompt`, which the web app also sends, counts as no prompt of the owner's own (`checkins.OwnPrompt`): the reminder then gives Dispatch's guide in its place, and a prompt that an owner wrote stays above the form as it was written, with no migration of the rows.

- The session answers a reminder with a report (`POST /api/v2/issues/{key}/check-in/reports`): a comment in the check-in's thread whose text `checkinreport.Text` writes from the fields, and whose `check_in_id` and `check_in_due_at` mark it as the report for one due time.
  The due time is that of the newest `check_in.reminded` to the check-in's current session since `session_since` (`checkins.RemindedDueSQL`), and before that session's first reminder the next due time (`checkins.ReportDue`).
  The write takes the check-in's row lock and then looks for a report at that due time, so a second report is `409 CHECK_IN_REPORTED`; the unique index on the pair, without deleted comments, only backs that up.
  A report may name in `due_at` the due time it answers, and the same lock holds that against the due time of the moment, so a reminder recorded between the form's read and the report is `409 CHECK_IN_DUE_MOVED` and no report of the time before stands under the new due time.
  A read gives the fields as `checkinreport.Parse` reads the comment's text, so an edit that keeps the form changes them, and an edit that breaks it leaves `fields` out.
  `GET /api/v2/issues/{key}/check-in/report-form` gives the due time, the report of that due time and the tasks under way by the rule of the issue's timeline, which the report route uses too: `issues.ReadTaskStates` reads the tasks as `GET /api/v2/issues/{key}?include=timeline` does, and `timelineTask.underWay` decides for both, so the `dispatch check-in` command writes its form without a rule of its own; the command reads the filled form and sends its fields to the report route.

- Two clocks judge a check-in.
  The check-in clock (`Server.CheckInClock`) decides due times, marks and the `now` an answer gives, and a testhooks build moves it by an offset (`checkins.OffsetClock`, `POST /api/v1/check-ins/_test/clock`).
  That offset lives in one Dispatch process, so a test stack that moves it runs one API process.
  The database's clock orders a reminder against the posts of the thread: a reminder's `inserted_at` and a comment's `created_at` both come from `clock_timestamp()`, so which posts answer a reminder never depends on the check-in clock.
  The check-in clock gives the length of a silence, which starts at the first unanswered reminder's `recorded_at`, and decides when a check-in is not reminded, a mark that wins over a silence.

### The NATS account layout

- `natslayout` declares each step of the hub's move out of NATS's global account: the step's accounts, where each identity sits, the imports and exports between them, and the server tag that names the step.
  `native` is the layout of servers that start with it and hold the mail, the role stores, fan-out's state and the session records, without the notification stream.
  Such servers hold no stream yet, so they can start with sessions, programs and stores in accounts of their own, which a server with streams reaches only in steps.
  Programs that follow topics under their own name stand at `native` in `PROGRAMS`, apart from the sessions, so a right to send that they get later brings no crossing to a session.
  The two steps of the move have no place for them.
  What this document says of a layout step, of the first hold or of the containment cut is about the two steps of that move, `first-hold` and `containment`, unless it names `native`.
  Its crossings follow from the rights in `natsgrant`: each entry that reaches a store there becomes an import from that store's account, and an entry that no store of any server takes stops the declaration with the entry's name.
  It is the one source of the layout: Cipher's callout places a client by the step its server's tags name, `infra/core` renders a step's accounts from it, and the writer hold's command reads the same declaration.
  Its one NATS configuration scanner, `PrepareConf`, which the broker also links through `internal/cipher/config`, accepts only the forms the renders and the bundled chart write and refuses everything else, and resolves in memory only the includes and variables its caller allows, so nats-server's parser reads no file and no environment variable.
  `staticcensus` reads a rendered `auth.conf` through it with nothing allowed.
  The declared-graph digest reads rendered configuration through it with nothing allowed.
  It leaves out the declaration's closed per-stack crossing kinds, and also users, default permissions, the authorization block, `no_auth_user`, the ping settings and the server tags, so an equal digest does not show that grants are equal.
  `infra/core`'s closed-limit check reads generated hub configuration through it with the chart's `auth.conf` include and its three route and server-name variables allowed.
  It also writes and reads the entry `envoy-file`, by which a hub's `auth.conf` names itself: the name of its ConfigMap and the hash of the file without the entry, in `server_metadata`, which every server reports.
  The servers of one hub have configurations that differ around that file, so nats-server's own digest of its configuration cannot name it.

- `natslayout/reviewed` holds the reviewed data that judges a declaration: the placements, the family table and its classification, the closed lists and the fixture writer grants.
  `native.json` is the same for `native`: its accounts with their stores, each crossing, and the kinds of login that have no place there.
  It is written apart from the code it judges and imports nothing of `natslayout`, so a change to that code cannot move the expectation with it.
  A family that a store captures names that store's account at each step, so the closed-list checks follow a bucket when it moves out of `JETSTREAM`.
  Each family, one that no store captures too, is also judged at the account that holds `ENVOY_NOTIFICATIONS`, where the layout has one, and so is a Legion lane without a row.
  It is a condition of this list that the writer of a family on it publishes only on subjects that it has made itself.

- `natslayout/verify` derives each refusal of a declaration, naming its rule, from the declaration, its occupants' grants and the subjects its streams capture or can take.
  It decides nothing at run time: `infra/core` runs it before it writes a step, and the layout's tests run it on the declaration.
  At the containment step it judges `reviewed`'s cut writer sets, the grants each cut leaves its writers, not the rendered listener grants, which hold more; a static user that the hub renders is judged by its rendered grant.
  At `native` it refuses a layout whose logins or crossings are not those that `reviewed` lists, a right on a store that nothing carries there, and a crossing that no right needs.
  It also refuses what would let the server's answer to a request reach a store that the request names as its reply address, or a session's live mail and its answers from the read service and the role service.
  What Dispatch sends a session for the live view crosses as streams, and a stream can carry such an answer.
  One subject may reach an account from two others only for the read service's calls and answers, from `SESSION` and `PROGRAMS`.
  So each answer of the read service reaches both accounts, and only the grants there keep a session from a program's answer, and a program from a session's.

- `natscensus` reads what every declared server holds, its connections and its accounts' graphs, through the system account, for the writer hold's census, and judges none of it.
  It reads the accounts alone for `natsproof`, with what each server said of itself before its first answer and after its last.
  A refused read of accounts gives no accounts, but still what each server said of itself, so that a server on another file is known while another one is silent.
  It reads the accounts from the servers' monitoring ports too, for a caller that may sign in to no server; both ways give `natsproof` the same reading.
  At those ports, it takes a server's answer about its streams and consumers only while that server is up to date with its JetStream leader, since the leader gives it their list.
  There it asks for the accounts only whether JetStream is on, since a server has its accounts from its own file.

- `natsproof` compares the accounts that every server of a hub runs with those of the hub's file, and writes the proof of a full match.
  It writes none where a store takes what a reader delivers: the caller must give it the stores of after the deploy, so that no caller can leave this look out.
  It loads the file with nats-server's own code, in a server of its process that nothing can reach, so the entries that a server adds, its default values and its sums of weights are on both sides and stand in no list here.
  `natslayout` and the grant packages may not link nats-server, so the comparison stands apart from them.
  Its caller gives it a reader of the servers, a reader of the file and the access to the ConfigMap of the proof, so it finds no cluster by itself.

- `natscensus.FindStoredReaders` finds the consumers that deliver to a subject that a stream of their own account takes, now or after a deploy.
  It asks no server: its caller gives it one JetStream answer for each server that must answer, so a caller on the monitoring port and a caller on the system account use one rule.
  It refuses a cluster with more JetStream servers than its caller names.
  Only a caller that has seen that no other server runs may use `FindStoredReadersOnRunning`, which takes such a cluster, since JetStream still counts a server that has gone.
  Its error counts the readers of each store and names no reader and no subject, since both can hold the name of a project or a session.

- `natslevel` names the login levels of a clustered hub and holds their records, one file for each level above 0: a list of subjects, with the grants that are exempt from each.
  No client that signs in at that level can publish on a subject of the list, except one with an exempt grant.
  The hub's render, the auth service and `natsgrant` take a level's names from it, and it imports the standard library alone, because a record that stood in the package that it judges could change with it.

- The [infrastructure component](infra/ARCHITECTURE.md#nats-authorization) owns the hub's authorization assembly and the checks on static users.

### The infrastructure module

The [Envoy infrastructure architecture](infra/ARCHITECTURE.md) describes the separately released Pulumi components, their dependency rules and the `envoy-infra` command.

## Invariants

- The Envoy image also carries the `envoy-infra` command, which lets a deployment run [infrastructure operations](infra/ARCHITECTURE.md#build-and-deploy) from the image it already pins.

- A hub's empty metadata disk waits in the `envoy-empty-disk` init container before `nats-server` starts.
  A whole metadata disk passes before mounted permissions or lacking-server entries are read.
  Otherwise admission requires an exact short-lived server permission, or both other servers' full health, their leaders' replicated-group evidence and the shared local-copy comparison.
  `hubcompare` owns that comparison for admission and recovery, while `emptydisk` owns the mounted permission contract and reads lacking-server entries through `topology`.
  The lacking-server ConfigMap's exact presence marker distinguishes a readable empty object from an absent optional projection, and `topology` excludes that marker from restart reasons.
  Only the compatible deploy initializes that marker; entry writers preserve an existing marker with key-only writes or resource-version checks, so rollback can remove it after stopping the initializer.
  What the gate remembers from an earlier reading ends when a later one does not confirm it, so an incomplete reading neither admits a server nor names one; only a hole stays, until the same store is equal again.
  A store is the same one by its `stream_raft_group`, which the metadata gives to every server, and not by its creation time, which can differ between whole servers after a restore.
  The admission gate changes no disk or Kubernetes object; recovery writes temporary permissions through its resource-version-checked ConfigMap adapter.
  A server that still fills counts as lost where a group has had no leader for ten minutes although both others run, or where its filling has stopped.
  Its log can still hold the only copy of a confirmed message, so the alarm shows both states and a person decides.
  The alarm names that server by what the stores hold and never by its health, since the server with every message can be unhealthy too while a group has no leader.
  `cmd/envoy-empty-disk/README.md` describes the image entry point, mounted files, waiting signal and aggregate comparison's limits.

- Broker test IO give-up is admitted against the process's actual declared development backend and test-enabled build, never a guessed remote store.
  A diagnostic opens no store and, with give-up unset, requires no backend declaration even inside a pod.
  The admitted process clock replaces the judge's HTTP, sender, startup and access-read bounds without changing token, proof, grant or hold lifetimes.
  The judge stores that clock once at construction so its clients, startup aggregate and access reads cannot receive independently supplied clocks.
  Sender clock injection remains internal to preserve the public client's configuration contract.
  Nil clocks preserve product IO bounds; the shared reader's armed bounds also affect judge runs and assignee reads, while earlier parents still win.
  Armed callers can also end their own wait for another trade or token invalidation; one caller's cancellation never ends the trade another caller owns.
  An inactive-token refusal still invalidates the matching cached token when that wait is canceled, without clearing a replacement.

- No id repeats after a restore as long as Dispatch draws at most 500 ids in any one second, rolled-back draws included, and never 60,000 while one raise runs; at least three minutes lie between the last start before the backup and the start after the restore; more than a second lies between the last start of all and that start; a start counts from the moment its raise reads the database's clock, after its migrations, and that clock does not go back; and the first process that writes after the restore runs this build.
  A first start with the sequence ahead of its clock is outside this limit.
  Each starting process raises the sequence to the database clock in milliseconds when it stands more than sixty seconds behind.

- A process started with `ENVOY_STREAMS_OPERATOR_MADE=1` makes, changes and deletes no stream or bucket: the topology Job's table (`topology.Declared`), the hub's session listener at its start and `envoy-infra buckets create` make them, and such a process opens each store it needs and names the maker of one it finds missing.
  A store that a later release adds to such a process holds up no start, though the process may try to open it before it is ready, so a release whose row the topology Job has not applied yet still serves and waits for that store.
  The delivery lease's bucket is the exception: while it is missing, the listener stays up but not ready, serves no `/v1` or webhook route and waits, since it cannot know until then whether another pod delivers.
  A wait of a ready process for a store that is no copied bucket writes the line that names the store again at least every minute, or at each pass where the wait's own period is longer (`pace.Repeat`), so the output of a waiting process keeps showing which store it waits for.
  The listener's wait for the merge state has such a longer period: its pause reaches one minute, and each try to open the bucket takes time of its own.
  `internal/storeaudit` holds this invariant: it runs each listener and each half of Dispatch against a hub, and `docs/testing/the-store-audit.md` at the repository root says how to run it for a release.
  Correct new code needs no name added to that package, so a name that a change must add there, in the list of stores that may hold up a start, means that a release needs its store before it starts, which this invariant forbids.

- A session receives its messages through its own durable consumer on `ENVOY_NOTIFICATIONS`, which keeps its place while it is away and acks only what it took.
  Session delivery permits no plain NATS subscription or fallback.
  Delivery is at least once, and topics are not ordered against each other.
  The notification stream keeps ordinary notifications and any session CI references and receipts for up to 72 hours, including while a session consumer is absent.
  With interest retention enabled, the session listener's retention durable keeps these messages to that age.
  `ENVOY_CI_COPIES` stores, for up to 12 hours, a copy of each GitHub continuous integration body holding only the fields Dispatch's CI intake reads (`githubbody.ProjectCICopy`), or an oversize marker.
  `ENVOY_CI_RECEIPTS` stores a body-free receipt for Dispatch for up to 72 hours.
  The webhook listener stores the copy, the receipt and the CI lane's message before it writes its own CI records, so a refused record write costs Dispatch nothing, also when GitHub never sends the delivery again.
  Only deliveries matching a durably registered `ci` follower also produce a reference and receipt on the notification stream.
  The session listener resolves the reference without changing the session's resume position or opening a second consumer.
  Once the body is gone, the reference stands for the message without its body, unless the session's record says that its follows also take the receipt, which then stands for both.
  A session's `done` acknowledges the message on the session's own consumer, and never on the listener's durable, so a listener that starts again reads each copy its durable still holds, one that the session took included.

- `store.ListFollowers` is an index of who follows CI events and single pull requests by the newest list that a session has in the log, `notifications.envoy.list.<session>`, the list of a session on the new message path.
  It keeps these two kinds of topics in memory and no other, by the rules that the listener already has (`contracts.IsGithubCIKindSubject`, `mergestate.NamesPullRequest`), so a follow of a whole repository counts for neither.
  The end of a session names no topic, and the topics that a handover repeats do not count, so a successor follows what its own list says.
  The end of a move repeats the topics of the list that it ends, and they still count as followed until the log drops that entry, because the session's row can lack them until the move is done; the index does not name that session.
  It answers whether a session follows a topic, which sessions do, and what each session follows.
  Where the index cannot begin to read, it tries each second and says why once.
  Before it says that nobody follows a topic, and before it names sessions, it asks the log's leader for the newest list and waits until it has read that far, for a second at most.
  Where it cannot show that, each topic counts as followed (`Follows`), and a question that names sessions gets an error and no session (`store.ErrListsBehind`).
  While it reads the newest list of every session, at each start and each time its reader has to begin anew, and after the log was replaced or went back, `Follows` says yes at once, and the other questions wait their second for that reading.
  At the end of each such reading, and each minute after it, it compares the sessions whose lists the leader names with the sessions whose lists it got.
  While it cannot read or decode the newest list of any session, each topic counts as followed, until that session stores a readable list or the log drops this one; the index names no such session, and one WARN does.
  So whether a session follows a topic it answers with a yes too many rather than with one too few.
  A yes it says at once, and it can rest on a list that has changed since.
  What a session follows ends with its next list, or once the log has dropped the list: each minute the index forgets the lists below the log's first number.
  Each time it has read every newest list anew, it also forgets a session whose list the log no longer gave it, as after the log was replaced.
  A reader that is behind and has brought no list for a minute begins anew.

- To answer a check settlement request, the listener reads retained or live settlements through a temporary JetStream pull consumer on `ENVOY_NOTIFICATIONS` and matches the exact repository, pull request and full head SHA.
  The listener uses `AckNone` for this consumer, sends no acknowledgments and saves no resume position.
  It attempts to delete the named consumer under a separate, one-second cleanup deadline even if cancellation interrupts creation.
  A consumer that appears after the delete, or that the listener cannot reach to delete, expires after a minute of inactivity.

- The topology declares `envoy_fanout`, with the reader of each slice's rows and behind marks, and `envoy_fanout_liveness`.
  No program in this build uses them.
  `envoy_fanout` keeps one value of each key, refuses roll-ups and lets a message carry an age of its own, so a row ends by itself while places, owners and behind marks stand.
  Provisioning makes fan-out's sixteen readers of `ENVOY_NOTIFICATIONS` by name (`topology.FanoutLogReaders`).
  The configuration of that stream belongs to the listener, and provisioning changes two parts of it.
  It turns on `deny_delete` and `deny_purge`, so that a message leaves the stream only by the stream's own limits, and it adds the lanes that `ENVOY_TOPOLOGY_ADD_LANES` names.
  Only fan-out's storing login (`natsgrant.Fanout`) sets one of the 24 readers back or pulls from it.
  That grant holds no direct get, since a server that is behind can answer one, and no right on a reply prefix but its own.

- The listener's stream writer keeps the JetStream fast-batch setting (`allow_batched`) of `ENVOY_NOTIFICATIONS` as it reads it right before each write, and keeps atomic batches off.
  An update that is sent again, after one that got no answer or that overlapped another start's, uses a read from before a pause of 25 ms.
  The writer makes that read itself and takes no setting from its caller, because a start can wait for the stream's leader, and a switch of retention reads its durables, between the caller's own read and the write.
  A stream update has no compare-and-swap, so a change that somebody makes between the writer's read and its write can still be undone.
  nats.go's legacy stream configuration drops the setting, so the writer takes only a JetStream context that also has the two calls that keep it (`servedJetStream`), and a wrapper that lacks one of them does not compile there.
  The same code updates a KV bucket's stream from its caller's read, with nats.go's plain calls, because Envoy's buckets hold no such setting.
  Fast batches go only where the setting is on.

- The notification stream's four end readers (`NextStoredMessage`, `FirstStoredMessageSince`, `LastStoredMessage` and `LastStoredSequence`) answer `nats.ErrMsgNotFound` or zero only when the leader lists no message the read requested, and a listed message they cannot read twice is `bus.ErrUnreadableSubject`, which callers in the listener, Dispatch's outbox and the session reaper treat as an unfinished read.
  A newer nats-server can answer the read of a message that it holds and cannot load with 500 and `err_code` 10051, where 2.15.4 answers "no message found".
  `bus.LeaderReturnedNoMessage` takes both for one answer.
  Only a read with the leader's list or state behind it uses it, or one whose miss loses nothing.
  A read whose miss lets its caller write or delete, such as `bus.KeyValue.GetFromLeader`, answers the server's error.
  A read at a known sequence (`StoredMessageAt`, `KeptMessageAt`) holds to the same rule by the leader's own state, and its request names no subject: nats-server would search for the subject from there on, with the stream locked.
  The read of a session's stored copy (`StoredCopyAt`) asks that state before it searches the subjects that its caller names, so only a copy that stands and that no read by number returns costs a search.
  `StoredSubjects`, which lists the subjects a lane holds, follows the same rule: an answer that is not the leader's, or that lists fewer subjects than it counts, is an error, so a subject missing from its list held nothing at or below the stream sequence that the answer names.
  A member of a stream's several copies whose Raft node does not run yet names itself as the leader, gives no time since when, and can hold less than the stream, so its answer is not the leader's (`bus.AnsweredByLeader`).
  A server whose copy had a write error stays in the stream's group, knows no leader and answers at once, beside the leader, until it is restarted.
  A client takes the first answer to a request.
  So a key list, the read of a listed key, the state that a listing of the private projects or a read of the webhook marks starts from, each request of the reader of the private list (`internal/privatelist`) and each read of session mail's stores (`internal/catchup/stores`) are asked again where the first answer is not the leader's, for up to a second.
  A watcher's catch-up read, the identity of the CI copies stream, that of the known-session stream in a registration's answer, each question that the stores of the role service put to a leader (`bus.AskLeader`) and each question of `presence.ReadSession`, for a page of its key list or for a presence, follow the same rule.
  Once one read of a caller has used up its second, the caller's later reads take the first answer (`bus.LeaderAsks`).
  That reaches the leader from a client whose server is not nearer to the broken one than to the leader; from there, and from the broken server itself, the broken one answers first each time.
  All calls of one replica of the read service share the questions for the state of a store, so there the stream remembers it and not the call: its next questions take the first answer until the leader has answered one.
  A shared read filter must not erase a role or session the caller already knows: the caller carries that identity to the single persistent-miss ERROR and count boundary.
  Identity belongs in the ERROR, never in metric labels; listener writer values remain bounded to `listener_session` and `listener_role`, and caller identity cannot change another service's configured writer.

- An answer about another stream is no answer, and neither is a message of another subject or number than the one asked for (`bus.ErrOtherAnswer`).
  The bus compares both for each read of a stream's info, each open of a bucket and each read of a stored message that goes through it, and `presence`, `publish` and the role service's stores compare them in the reads that they send themselves.
  `FirstStoredMessageSince` passes by a message from before its time and reads on behind it: that can be a right answer too, where a new leader's clock is behind.
  An error names no stream, so a "not found" that answers another question is taken for the answer wherever the reader does not look at the answer's type; a key list and a page of `presence.ReadSession`'s key list look at it.
  The ordinary `Get`, `GetWithin` and `GetRevision` of a bucket compare nothing, because nats.go puts the asked key on whatever message comes.
  nats.go's `StreamInfo` and its open of a bucket end the program on a successful answer of another type, before the bus can compare it.

- A relay remembers settled messages only so that a late answer still counts, and forgetting one never decides delivery, acknowledgement, retry or authorization.
  It keeps at most 1,024 messages of a session that it acknowledged without a counted completion, and past that forgets the one with the lowest stream sequence and counts it in `envoy_session_delivery_history_evicted_total`.
  A late completion of a forgotten message counts nothing and sends no role receipt: the price of a window that no session can grow, where an admission limit would stall the session's mail.
  A forgotten message's done sequence stays under the ack floor's rule, so a later copy counts no second receipt; the limit bounds neither those sequences nor the record's bytes.
  `docs/architecture.md`, "What the record holds", has the rules.

- A role receipt a relay owes outlives its message's place in that memory: until the receipt is stored, refused or given up, any acknowledgement of the message reaches it, after the relay's end too, and the listener's shutdown waits for each acknowledgement and the receipt it starts.
  A read of the event stream that began before a relay started on a stream decides nothing about that stream's messages.

- For a moment after a durable's create is sent, and again as its leader is elected, no NATS server answers a request about that durable.
  So a listener sends an unanswered read of the ClickHouse or retention durable again, within the limit of the step that asks.
  It also sends an unanswered create of either durable again, because with `action=create` the server changes no durable that exists.
  A send that drew no answer in time stays open, and the first answer of any send counts, so a hub that answers slowly serves a start no worse than one send that waits.
  If the client identifies a resend as refused before it left a reconnecting connection, it waits for reconnection while any earlier send can still answer.
  A refusal that does not identify that connection, as with the durable creates, ends the wait only if no earlier send is open.
  Before sending again, the listener gives any open sends another 25 ms to answer, after waiting for reconnection if the send was lost with its connection.
  ClickHouse's create and the read of a durable that another start made first share 10 s.
  Each starts with an answer wait of at most half the time remaining, even after a slow read before the create.
  A server can answer that second create before the durable has a leader, so after the create of the retention durable the listener waits for the leader.
  It asks about the retention durables at a start, after a reconnect and at each keeper pass, and about the ClickHouse durable at a start alone.
  A keeper pass starts with a 10 s answer wait for each durable request, because nothing waits for the pass and a slow hub needs no more requests.

- The listener's owed-copy presence and CI-copy reference resolution share one exact-sequence membership proof in the bus, on the stream each caller names.
  An exact message GET's not-found reply alone cannot distinguish removal from unreadable storage.
  Each batch collects its selected exact GETs before at most one final leader-authoritative detailed stream-info response; that response never decides a later GET.
  Readable positives survive unrelated failures.
  No exact GET or final detailed request is asked again, so a transport failure stops the batch with its first cause, and an unanswered request holds the batch until its context ends, which is the client's request wait (10 s by default) when the caller sets no deadline.
  Absence requires a complete, consistent deletion list or a target below the retained first sequence, bound to the listener's metadata stream identity or CI's recorded epoch on that same response.
  Explicitly lost, above-tail, and in-range unlisted targets remain unresolved without settlement, positive caching, or repair authorization.
  The leader's final state proves an absence in one of two ways, and only once that state passes every check: the deleted count matches the list, the span arithmetic holds, and the list is in order and within bounds.
  The body behind a CI-copy reference whose exact read answers not-found is gone on that proof for the reference's recorded copy-stream epoch.
  It is also gone where the copy stream's leader answers that final observation at a newer epoch with complete, consistent state that places the reference's sequence below its first sequence, among its listed deletions, or above its last.
  An epoch is only the stream's creation time, so an older epoch or an in-range sequence the newer stream does not list proves nothing.
  A server that still holds a deleted stream can answer its older epoch, a restore changes the time, and a receipt can name an older epoch with the live stream's sequence ([recreating `ENVOY_CI_COPIES`](deploy/README.md#recreating-envoy_ci_copies)).
  Those answers, a lost sequence, incomplete state, a missing copy stream and any other not-found are logged and returned to the existing NAK retry.
  A lost sequence keeps the frame unacknowledged also where it is below the first sequence or listed deleted, and so does an unanswered or non-leader final proof.
  Session-serving Listener, ListenerHost and Edge grants include the copy stream's exact INFO request beside their existing GET, without adding copy writes or incarnation-advisory subscriptions.
  Broker-issued grants require the updated issuing service and renewed issuance; static built grants require the updated infrastructure release and applied configuration, and explicit custom grants need the same exact read.
  Existing connections with an older issued grant remain unresolved until ordinary renewal or reconnect supplies it.
  Independent prefix expiry remains separate.
  Independently proven loss authorizes a canonical GitHub object read; only its matching usable answer applied by the intake covers matching object debts through the read-start boundary.
  That coverage may include another copy of the same object, also one past the lost range, without proving that copy absent or delivered.
  A claim, failed read, or unusable answer is not coverage, and canonical recovery does not reconstruct every historical webhook field.
  The detailed response costs O(B + H log H) server work and O(H) deletion-list bytes for B blocks and H holes, plus lost-data entries; a client deadline does not bound that server work.
  Membership at that observation is not an anti-rollback guarantee.

- The CI-copy reference's absence rule leaves three cases, each reached only where an operator step was skipped.
  Two skipped recreations: with copy streams E1, E2 and E3 made in turn and E3 live, a receipt can name E1 with E3's sequence, and a server that still holds E2 can answer at E2, newer than E1, with that sequence above its last, so the relay treats the copy body as gone.
  A hub move with a writer running: a restore whose snapshot lacks the copy leads the relay to treat the copy body as gone while only the source hub holds the copy; the move stops every writer first ([the same users](infra/docs/nats-hub.md#the-same-users)).
  The same-epoch paths: in the receipt race, a stale answer at the reference's own epoch with the sequence below its first counts as a gone body, and so does a stale GET that finds an older message at that sequence; both come from the same-epoch proof and the copy's own checks, not from the newer-epoch proof.

- A write of Dispatch waits for the lock of an issue, a document, a project or the head of a pull request only in `store.Pool.BeginInTurn`, which opens the write's transaction and takes its locks, but for the functions that `outside_turn.txt` lists (below).
  The writers of one process wait for each other in memory, in the order in which they came and with no connection, so one busy issue cannot take the pool's connections from the rest of the process.
  A request pool and its system pool have one such order between them, so a request and the server's own work wait for each other in it.
  Writers that share a lock hold each other up only where one of them stands at that lock.
  A write that needs several locks has a place at each of them while it waits for one, but only for the first 10 s of its request's waits (`store.TurnLimits.Release`).
  After that it keeps its place at the busy lock alone, in memory and in Postgres, and takes the others anew once that one is free, so that one stuck issue does not stop the writes of free ones.
  Where it needs alone a lock that is none of an issue, a document, a project or a board, it leaves Postgres's line for that lock and tries again until nobody has it, because its place there would stop all who share it.
  Of these writers, only those that wait for another process stand at a lock in Postgres, and at most eight do at a time, for all locks together, or one less than the pool has connections.
  While these places are taken, a further writer tries again after pauses that grow to 200 ms, so that many busy issues do not load the database with tries.
  The writer that has waited longest gets the next free place at once, since one with a long pause would otherwise lose it to a newcomer.
  `store.TurnLimits` can refuse a request that has committed no write of its own, with `429 EDIT_QUEUE_FULL` and nothing stored, for the time that it waited or the requests that it found waiting, and both limits are off.
  While some writes still wait in functions outside the turn, a request that was refused and sent again would lose its place to them each time.
  A write that carries out a row of a Going plan waits 10 s at a time (`store.WithTurnWait`), because its run holds a connection meanwhile, and the row then tries again.
  No limit ever applies to the record of what a stop withdrew, since a second stop finds no turn to stop.
  The queue keeps no note of who waits for what: each change of a turn reads it anew for all turns (`turnOrder`), since a note goes stale when a third turn comes or goes.
  Postgres cannot see a cycle that is half in memory, so a writer in memory holds no lock, and the writers at a lock in Postgres take their locks in one order.
  The lock of a project's board comes last in that order: a create and a board move only try it, and when another write holds it, they give every lock back, wait for it alone and then only try the others.
  A write's opening, the part up to its last lock, runs again after each wait, so it changes nothing outside its transaction.
  A write takes the rows of all projects in which it writes events in one statement, in the order of their keys, before its first write; the event of a delivery order is not the write's.
  It takes them in its opening, unless work on a document follows: during that work, another write whose event needs such a row would wait, and the live feed waits for each write that has written an event.
  A write with such work takes them directly before its first write, and waits for them in Postgres, with its connection and its locks.
  A write that publishes to an open document, or closes the room of one that it removed, keeps its turn until that is over (`store.HoldTurn`).

- A step that the server starts by itself waits in `store.Pool.InBackground`: it lets each write of its process go first for 5 s, or for half of the time that its caller leaves it if that is less, then takes its place behind them, and its opening or its work is stopped when it keeps its locks for as long as it may.
  Two steps have no such limit: `settlement`, which has limits of its own (`docs/settlement_limit.go`), and `meaning-vector-attach`.
  A stopped step saves nothing and its next try does the same work again, so with a limit the largest project would never get its partition of the meaning vectors: the attach reads the whole table that the vectors leave.
  The attach holds the project, once, and no issue.
  Its work waits for nothing outside the database, and as for each step, Dispatch logs and counts it when it has kept its locks for more than 5 s.
  `architecture-sync` and the steps that run once (`graph-backfill`, `project-owners` and `references-rebuild`) have no such limit either.
  The write of a head's CI records (`ci-head-records`) may keep the head of its pull request for 70 s: 10 s to check it, and a minute to send one record after another to NATS.
  A pass that runs one step after another lets the writes go first for 5 s in all, not at each step (`store.WithBackgroundPass`), so an item behind several busy ones waits for them only once.
  The attach of a project's partition of the meaning vectors lets them go first for 1 s and waits for its turn for at most 5 s, since the same pass takes away the partition of a project that became private.
  The record of a graph's first try waits for at most 1 s, since its pass keeps the session that leads the builds of graphs, and a later pass builds the graph.
  The settle of an issue's check states gives way once, before its first part, and takes its place at once for each later part and round, since the issues behind it wait for its end.
  The write of a repository's default branch (`repository-branch`) may keep its locks for 15 s, since one batch corrects up to 500 finished pull requests.
  A sweep of deliveries still ends at its cutoff after one minute, a pass of tester notices after one minute, and a pass of the repair of asks after five.
  A step holds back in the same way for a lock that another process holds: until its time to give way is over it stands in no line for that lock, and tries again every 10 to 30 ms.
  That is the usual case in production, where these steps run in the `worker` process and people's writes in the `api` process.
  When the step gives its locks back, each other turn that waits for one of them, and that only this step holds up, goes before it takes them again.
  A write that finds a row busy lets those turns go first too if they had their place before it, since it cannot stand in line for a row and tries again from time to time.
  A turn that takes its place behind such a write waits for as long as the row is busy.
  What follows from something that has already happened, such as the outcome of a send, lets no write go first: it takes its place in the order when it comes, and no limit applies to it.

- A step that a block schema install overtakes keeps its place in the line of writers between its transactions (`store.KeepPlaceForRepeat`), so no later writer of the process goes before its repeat.
  One writer does: while the repeat loads a document, or an earlier write reads one that the step needs, a later write that needs none of the step's documents goes first.
  An earlier writer that gave way can go between them: the repeat can wait for it, so it must not wait for the place.
  The repeat goes on with the answer that the check before a write gave the first attempt, and a place that is kept holds no connection and no lock.
  A step of `store.Pool.InBackground` keeps no place for a repeat of its own, and it takes a place that its caller kept out of the line before it waits.

- After an edit and its events are out, Dispatch reads the document again to answer whether the edit's text is still there, and another read of that document can make this take seconds.
  The write has given its issue back by then, and keeps only its claim on the document (`store.ClaimDocument`, `store.LeaveOwners`), so the next write of the issue does not wait for a check.
  The claim is in the process's memory alone, and each write that changes a document takes it in its opening: the next one of the same document waits for the check without a connection, and cannot change what the check finds.
  A write of several documents claims them in one call, so that it has its place at each from its first try on.

- `internal/dispatch/store/storetest/outside_turn.txt` lists the functions that still open a transaction of their own and wait in it; a test fails when it sees one that is missing there, and when a listed one uses `BeginInTurn`.

- A new version of a document repairs no reference that something else made wrong: the worker reads the document's comments, asks and messages again only where one of its questions changed (`docs.Service.settleScope`).
  So whatever changes where a `#id` leads, or which document a comment belongs to, must show in what `refs.ReadScopeChange` compares, or must owe each comment that it can affect a reading of its own (`refs_grammar_owed`).
  It compares the ask of each question, also of one that has none yet, between the settled version and the latest.
  For the versions between those two it compares the questions' names and the places they were copied from (`copied_from`).
  An ask that moves to another document changes no question that its comments name, so its trigger (`refs_grammar_owe_ask_scope`) owes the ask's comments and their replies.

- A task subagent has an exact private agent subject on its parent's consumer, not a separate login.
  For a direct send, the listener checks the parent's credential and the child's exact registered subject.
  A child subject confers no subscription to siblings or to a parent that did not register it.

- The two readers of the kept lanes, `NextKeptMessage` and `NewestKeptPosition`, answer by the rule of the notification stream's end readers: not found or zero only where the leader lists no such message, and `bus.ErrUnreadableSubject` for a listed one that cannot be read twice.
  `NextKeptMessage` steps from one kept message of any role to the next (`NextKeptOfAnyRole`), because a search by one role's subject holds the stream's publishes back for as long as the gap between two of its messages.
  The session listener sends one such search at a time (`WithKeptSearchesInTurn`), and its drains take what the walks of the process's one loop find, whether or not its sweep runs, since a listener that stands by for the lease serves claims too; Dispatch must not take turns, because the handovers of one role in a batch share a limit of five seconds.

- The listener's drain of a kept lane takes the next copy that the listener's last sweep walk found on the lane (`nextKeptCopyOn`, `cmd/listener/role_keep_walks.go`).
  A walked copy of the lane that the server cannot read fails the pass, and the listener walks again from there, so the next pass knows whether the server cannot read that copy alone or a whole part of the stream (below).
  A walk's end that it cannot read costs only the walk: the drain searches, since every role's drain rests on that one message.
  Where the server cannot read the message that the walk start rests on, the sweep's pass walks from the stream's start, which has no copy before it to hide, to the newest message it was told of (`keptRoleSweep.begin`).
  A pass that finds the stream holds a message there that the server cannot read walks every kept copy too, at WARN, as does each pass after it until one completes: a pass that ended there would leave every role unswept until that message left.

- A part of the notification stream that its leader cannot read, such as one storage block, holds up no kept message behind it.
  The listener's walk notes the part, and the drain of a lane that may have a message there moves the lane's cursor past it, names it in the cursor as a gap (`bus.KeptGap`), with the claim of a message there whose hand-over or end was under way, and writes one ERROR line.
  The sweep takes its lanes from the stream's count as well as from its walk, so a role whose only messages lie in the part gets its gap and its line too.
  Where no kept message that can be read lies behind the part, the part ends at the stream's last message, and that message is the proof that the stream is still the same.
  Later walks end there too while no more messages are kept and a search from behind it finds none, so the part does not grow with each message of another kind.
  The stream counts the messages of a lane but not where they lie, so a lane also gets a gap and a line for a message in the part that was handed over before, and for one damaged message elsewhere, unless its newest message can be read and lies before the part.
  A later walk that reads the part, under another leader or once this one reads it again, lists what lies there, and the lane's next drain hands it over ahead of newer messages.
  Where this one reads it again, the listener drops each walk that went past the part and the one that still runs, since that one can have gone over the part already while its end still lies before it.
  The listener keeps the note of a part for one term of the leader alone.
  Where an answer names another term, it drops the notes and every walk of the former term together, since a walk whose part nobody names any more would take a drain past the messages there with no gap and no line.
  That answer can also be a late one of a former leader.
  So the sweep's next walk then begins at the stream's start and notes the part again, also for a role whose only message lies there.
  The sweep asks for this where its walk begins, under the lock under which the notes go.
  For a drain reads from such a walk that every message before it which is still owed is named by a note of the same term, and a note goes only together with every walk that went past it.
  A pass that is given up leaves the walk from the start to the next one, and a change of the leader brings one such walk and not two.
  Each answer of a former leader costs one more walk, and the walks end with the answers.
  The sweep's next walk begins at the start of a gap while a message of it waits for a holder, since a walk that began inside a gap does not say what lies before it.
  `KeptRoleCursor.Standing` is the only answer to what a lane still owes, for the listener and for each program that takes over a lane or copies it.

- A gap has these limits.
  Its messages go out from its start on, so where each of two servers cannot read another part of it, those behind an unread part wait for a server that can read that one.
  A readable message between two unread parts that lie close together can fall into the gap with them, and the ERROR line then names the whole stretch.
  A cursor names four gaps at most; the lane stops before a fifth part, and one ERROR line and one count for each listener and leader say so.
  A forward behind the gap that got no answer is settled before the gap's messages, since the cursor holds one claim outside its gaps.
  With a live holder only the order suffers; with none the gap's messages wait until that later message's keep time is over, an hour as a rule and three hours at most, and until then their senders hear nothing and the role is not woken for them.
  Dispatch's outbox goes by the cursor's `Kept` alone, so once a gap can be read again a new event can go out ahead of its messages until the lane's next drain.
  On a listener that has walked nothing, such as a standby, the first event that comes through the role service can go ahead of a gap that can be read again.
  A listener whose write of a gap got no answer writes the ERROR line and the count at its next drain or sweep of the lane that can read the cursor.
  Where it stops first, its log holds only the WARN line of its walk, which names the unread part and the server, but neither the role nor a count.
  The listener knows its own write by the first record after the one that the write expected, since another listener can have written since.
  It looks for that record a stretch at a time, beside the lane's drain and never in its way, so behind another unread part the line waits until that part can be read.

- Where a lane's cursor record lies in that part too, nobody knows which of the lane's messages up to the part's end were handed over.
  So the drain writes a new record behind the part, whose gap says where to look for the old one, and those messages are not handed over, do not end by their age and are answered as unread until the old record is read or has left the stream.
  The server's refusal of a first write names the old record, which the drain then reads alone; where no server named it, a walk that has read as many of the lane's records as the stream counts, with no unread part between the old record and the gap's end, proves which one it is.
  A server that refuses the new record and names no sequence (nats-io/nats-server#9072) leaves the lane waiting until another server leads.
  Where no walk has noted a part that holds the record, the sweep's next walk begins at the stream's start, since the record's block can have gone bad after a walk had passed it.
  The drain writes no new record before walks that have ended, or its own reads, have gone over all that lies behind the last noted part: the old record can lie in a part that nobody has noted yet, and a new one that covers less would hand its messages over twice.
  A walk that began behind a place says nothing of it, and where a walk read the old record before its block went bad, the drain reads once more from the record's own number on, which finds that block.
  Where the record alone is damaged, outside each noted part, the lane waits and the listener reports it once.

- A kept message that NATS cannot load alone, and passes over, can stay undelivered: once it can be read again it is handed over only where no later message of its lane was.
  The listener's sweep compares the stream's count of each lane with what its walks have read since the stream's start, and writes an ERROR line and counts the message once two passes in a row miss it.
  A pass comes every five minutes, and after a first miss the next one comes at once, at most once between two regular ones.
  Each listener does so for itself, and again after its restart, a change of the leader, a late answer of a former leader or the opening of a part that it had noted, since it keeps in memory what it told.
  Such a line alone does not show a second loss.
  It remembers over a change of the leader which messages it has read, since a sequence is the same on every server, and forgets then how far the former leader was read and what it lacked.
  It reads a message that a later walk no longer lists once more by its sequence, so one that has left the stream hides no loss, and one that the lane's cursor is done with is none, also where the damage shows only under the next leader.
  A message that waited when the listener last read it is missing though the cursor has passed it since, unless this listener handed it over, because a drain passes a damaged message with no word.
  So one that another listener handed over in between, and that then went bad, is told of too.
  A message that was handed over and went bad before the listener's sweep first read it, as after its restart or after it took the sweep over, counts as missing all the same, since nothing says where it lies.
  A drain that ends at such a message reports nothing, since each retry of the lane ends there again.
  A listener keeps the numbers of what it handed over only while it sweeps, since only a sweep asks for them and only a sweep clears them.

- While a part is noted, a damaged message that waited when the listener last read it is known by its number, so it is told of by itself, as without a part.
  One that the listener had not read before, as after its restart, counts as one of the part where its lane's newest message lies in or behind the part, and the gap's ERROR line is then the one that tells of it.
  Where the lane's cursor lies behind the part already, no gap is written, so neither the role nor the sender hears of a message that the listener had not read until another server leads or this one gets a new disk; the WARN line on the part says so.

- A damaged message goes untold where the leader changes before two passes in a row have missed it: if a later message of its lane goes out meanwhile and the next leader can read the damaged one, no pass misses it any more, and neither the role nor the sender hears of it.
  That window is up to five minutes long, since the change can come before any pass has missed the message; a restart of the listener that sweeps, or a move of the sweep, only begins the two passes anew.
  A second damaged message of a lane goes untold where one that was told of leaves the stream between the same two passes, until the leader changes or the listener restarts, since the listener remembers how many it told of and not which.
  A damaged message that is the last of its lane, and that the same leader can read again, waits for the role's next claim or message, for a change of the leader, or for a new start or a move of the sweep.
  Until then the role is not woken for it and its sender does not hear that its hour is over, and where none of these comes it leaves the stream with the ERROR line alone.

- Above 100,000 subjects under the kept messages, cursor records and expiry notices among them, the listener has no count, since NATS lists at most 100,000 in one answer and the listener reads one answer.
  Then no missing message is told of, and while a part cannot be read, a lane whose cursor lies before the part's end gets nothing from behind it, also with nothing of its own in the part, until another server leads that can read it.
  One WARN line for each change into that state says so and gives the number of subjects, also where no part is noted.

- A per-session form, the subject a publisher stores a copy for one session on (Dispatch's `notifications.dispatch.agent.<project>.<sid>`, the merge-state copy, the broker's wake `notifications.envoy.brokerwake.<sid>` and Envoy's notice `notifications.envoy.notice.<project>.<sid>`), reaches only the session it names, as that session's own subject: its consumer filters on it with no follow, the durable path routes it by its subject, and a successor's hand-over carries it.
  The listener writes two of these forms for others: Dispatch's, for a send that names its event's `project`, and the merge state's, where `ENVOY_GITHUB_MERGE_STATE_FORM` is on.
  Both copies keep the logical message id that the three-token agent subject gives them, so the stream drops a copy that another release or another setting stores again on that subject.
  The merge-state form has `_` where a GitHub subject has its owner and repository, and names them after the session, so that no follow of a repository covers a copy.
  A follow that covers another session's form keeps every other event it covers, and the relay withholds the copy, judged by the stored subject.
  The relay withholds every session's list (`notifications.envoy.list.`) by its subject too, the session's own included, so no old filter brings a list to a session.
  The relay writes two headers of its own on each frame, never a stored message's: `Envoy-Subject`, the session's agent subject for a copy on its own form, since every deployed client takes a frame as its own only there, and `Envoy-Scope-Subject`, the subject the copy's projects are read from where that is not the shown subject: the form, or a trusted origin that is a form, an agent subject, or a role subject or kept role lane that names a project.
  An edge socket ends a frame whose scope subject it cannot read, and the message is lost, so a release that writes a new kind of scope subject follows one that reads it.
  Dispatch's form preserves a direct Send's first-handling proof for its named session, with the same enrollment checks and separate authenticated origin record as the legacy subject; the other forms do not qualify as a direct Send.
  The private rule, the edge rule, the edge socket and the expiry record judge one scope of a copy that one function derives (`checkedCopyScope`, `cmd/listener/copy_scope.go`): its session from the subject it is stored and shown under, its projects and repository from that subject, the subject it was first read on and the text.
  An edge socket takes the scope subject only in the one form the relay writes, judges the copy's scope from it with that function, and strips every case of the header before its host.

- `internal/visible` decides what a reader may see of a copy, as one pure function that reads no store and no clock.
  The caller hands in the reader's rights, the copy with its trusted origin, what it knows of the private projects (the whole list, a part of it, that none was ever written, or nothing yet), and whether it knows the projects that neither the subjects nor the text show (`Copy.ProjectsKnown`).
  `visible.CopyOf` makes a copy only of a frame that `copyrules.ReadStoredFrame` has checked, and one that the check refused is withheld from every session (`forged_topic`).
  Where something that the caller does not know could change the answer, the answer is `NotNow`, without a text, and the caller asks again.
  A message of Slack, by its origin or its topic, waits so until the list of private projects is whole, and so does its expiry record.
  The text of every other answer is ready for the session: `visible.Judge` also takes out of it what a Dispatch event holds for the servers alone.
  It also leaves a limited member's session nothing of a message's sender but the id, since the sender's title, folder, machine and roles can name a project that the member does not see.
  The listener and its expiry record keep no private-project rule of their own: both read a copy's projects and judge them through `internal/visible`.
  A copy whose subject or origin is a private name goes only to a session whose rights name the project of that name, whatever the list of private projects says, and one whose text is not the event of its name goes to nobody.
  A listener without a list judges such a copy too.

- A copy that fan-out stores is judged two times by `internal/visible`: `route` cuts its text when it is stored, and the read service judges the stored text again when it gives it out, since the reader's rights can have changed.
  The stored text no longer says which project recorded a check's result or holds a changed ask, because it goes to the session as it is.
  So the copy names those projects beside its text (`source_projects`), and only where fan-out knew all of them: without the list the second look takes them for unknown and keeps none of those results and asks.

- The first-handling proof of a direct Send is two stream records that the listener writes apart from the Send, so either can land after the session asks Dispatch to accept the Send.
  The session's accept names in `Prefer: wait` how long it still waits, and Dispatch waits for the records until one second before that end and accepts nothing by them after it, because a session that has given up already shows the Send as a card.
  The session sends it on every try, and after a lost answer it asks again at the latest halfway to that end.
  The listener makes the reads that the proof needs while it probes the session, so a slow answer to the probe takes none of their time (`enrollWhileProbing`, `cmd/listener/send_target.go`).

- Each forward and keep the listener stores names, in `Envoy-Origin-Subject` (`native.HeaderOriginSubject`), the subject its message was first published on, one value the listener sets and never takes from a route's caller, since that subject alone may name the project the message belongs to.
  The listener reads that header back only on the three-token agent subject and its own kept, resume and takeover lanes, and takes the stored subject everywhere else, so a publisher's own header proves nothing (`bus.KeepOf`).
  An edge listener's NATS user can publish on those subjects too (`natsgrant`), and so can Dispatch, whose grant builds on the listener's `notifications.>` (`natsgrant.Dispatch`) and which stores a person's message on the three-token agent subject, so the header proves where a message was first published only against publishers that are neither listeners nor Dispatch.
  Where only the header takes a copy past the payload limit, the bus omits it with a WARN line and a count unless a reader needs it for scope or the enabled publisher-source rule needs it to confirm the publisher.
  A reader needs it for scope where it could withhold the copy for that header and nothing else in the copy stands in for it (`bus.OriginNamesMore`): one that names a project or repository that the copy's own role and topic do not, as the private-project rule reads them; one of a GitHub event, of a Slack channel's, or of a team's or a meeting's, where the topic is not of that kind; one of the daemon's input to a session; one on the merge-state form, whose repository the edge rule reads from the payload; or a private one, whatever the copy names, since it holds the copy to the rule of a private record.
  The bus decides that by code of its own, which neither the private-project rule (`internal/visible`) nor the edge rule (`cmd/listener`) calls; the list of subject families that carry GitHub, channel, team or meeting events is shared, in `internal/contracts`, between the bus and `internal/visible`.
  So one test runs both rules over every subject family and refuses a header that the bus would drop and a reader needs.
  For such a header the listener stores no copy, tells the session the message names as its sender, and holds back no message behind it.
  In the same way the relay sends a frame without its scope subject where only that line makes it too large, but it keeps the line for such a header and for a copy stored on a per-session form, so the session gets the too-large notice instead.
  A frame never has that line for a private origin.
  Dispatch leaves that header its room: each message that it addresses to one session, or keeps for a role, leaves 8 KiB of the max payload free (`native.OriginHeaderRoomBytes`), and one that does not fit goes out as its stand-in, with the payload left out (`model.StandInFrame`), under the same id and key.
  A copy that Dispatch makes of a message it stored already, as the forward behind a keep, may use that room.
  A missing header or line permits nothing: a reader judges such a copy by the subject it is stored on, so a Dispatch direct message of no project that is handed over without either reaches no successor that a project rule limits.
  No reader takes an origin that is malformed or holds a wildcard (`bus.ConcreteSubject`), so the send route refuses a target that is no session id, and no path copies a role message that a client published by hand on such a subject, which nats-server allows for a literal `*` or `>`: the role lane, the durable path and the relay end it.
  The publish route refuses each topic with a part that is no subject token (`native.ValidSubjectToken`), since the native services write no copy that names such an origin.
  `contracts.SanitizeSubjectSegment` writes each character that this rule refuses as `_`, so a topic built from an owner, a repository, a ref or a workflow's file name passes it.

- With `ENVOY_LISTENER_FINISHED_BODY_LIMIT=1` (off by default) the send and publish routes also judge a message by its finished body (`copyrules.FinishedBody`, `finishedBodyTooLarge` in `cmd/listener/finished_body_limit.go`).
  A message over 1,000,000 bytes in that form is refused `413`, recorded `too_large` and counted once in `envoy_listener_finished_body_refused_total`, separately from a refusal of the server's payload limit.
  The initial check precedes sender admission and bus requests; later checks follow sender-stamp reads and may follow a stopped target's wake.
  A live role send measures the actual forward, including its dedupe prefix and holder epoch, immediately before publication.
  A hand-off to a stopped agent's daemon measures its stamped envelope too, and so does a send that goes on to the role service.
  The server's max-payload checks remain alongside these checks, including the real message-id header for keyed sends and each later send's own check (`checkSend`, `ownTopicTooLarge`, `bus.Client.RelayFrameTooLarge`).
  A kept forward is measured at HTTP admission in the form its drain builds (`roleForward.forwarded`), once with the prefixed key and once for each holder its `mention_dedupe_keys` names, with the widest epoch and time it can be given, since its eventual holder and store time are not known yet; the contracts bound no mention key's length, so the item's own keys are the longest any holder could get.

- In `Envoy-Origin-Subject` a message of Dispatch's that the role service hands over names the subject Dispatch sent it to the role service on, `envoy.roles.v1.send.dispatch.<caller>`, which the listener builds from the caller that the role service verified: a rule that reads the source from the first subject then sees Dispatch's own.
  That subject names no project, and the message's role and topic still do.
  A session's or a daemon's hand-over keeps the role's topic, since a session's send subject ends in a context id that no hand-over carries.

- `Envoy-Keep-Keyed` (`bus.Keep.Keyed`) marks a kept copy of a role send, whose sender repeats it under the same dedupe key and a new event id.
  The drain forwards such a copy under the id that a repeat takes, so the holder gets one message.
  The listener reads the mark on a kept role lane alone, and the mark does not prove that a listener wrote the copy: the sessions that share a host's NATS user can publish on `notifications.>` (`natsgrant.Host`).

- The drain of a kept role lane compares a kept message with every copy that stands in its way (`forwardKeptCopy`).
  Where the stream answers a forward's id with a copy it has, the drain reads that copy and compares it with the kept message, at the first id and again at each id after it.
  A message whose publisher names it by its key (`publisherNamesMessage`) is the same message by that key, so a copy of it that can be read is not compared.
  Past a withdrawn forward of the same message to the same role it goes on under `<the last id>:past-withdrawn:<sequence>`, as the publish route does.
  Past any other copy it goes on under `<the first id>:past-other:<sequence>`: one that holds another message, one of this message that another role withdrew, one on another subject, one that the listener refuses (`copyrules.ReadStoredFrame`) or cannot decode, one whose source `ENVOY_LISTENER_SOURCE_CHECK` refuses (`refuseForgedCopy`), and one that the stream proves gone.
  So a repeat, under an ordinary key, of a message that the holder read and that somebody then deleted from the stream arrives once more: the drain never waits for a copy that cannot come back.
  The two marks differ so that the publish route, which looks past a withdrawn copy, meets no other message there.
  The second mark counts from the first id so that the id does not grow with the number of messages under one key.
  With the source check off, a key that the host deduplicates by its minted-looking form goes past a copy under another key alone; with it on, past every copy but a readable one under its own key and one that left the stream.
  Every other collision of such a key ends at once with a `key_conflict` letter telling the sender to use a new key: a host that keeps no durable records remembers the key alone, and a listener of an earlier release may have relayed the copy that stands there, so under another storage id the host could still suppress the message.
  An unmarked copy under an ordinary key goes out under its event id.
  A marked copy under an ordinary key that does not fit under its key's id, or under a longer id past another copy, goes out under its own event id and in the envelope form that fits; a repeat of it can arrive a second time.
  A key of the minted form, whether its sender or Envoy chose it, uses a keyed storage id even without the mark, because the host deduplicates that key regardless of its storage id.
  Where the marked form of such a copy is too large, the drain sends the unmarked form under that form's own keyed storage id and compares a duplicate in the same way.
  Where that form does not fit either, the copy ends at once with a `too_large` letter, and holds up no message behind it.
  A listener's record of a forward under a logical caller-chosen key points to the actual stored holder copy; the record alone does not prove that a matching copy exists.
  The drain validates that copy's stored key form, holder, sequence and, with the source check on, its source, then compares its sender, words and reply metadata before suppressing a repeat, even where the caller chose a minted-looking key.
  A shortened recovery copy can recover the full stored holder message past a withdrawn forward when its event id, source, source event id and sender match.
  Another sender or source gains nothing by copying an event id.
  A forward past a withdrawn one takes its words from the stored holder copy, and its origin from the kept copy that the drain is walking, except that a copy on Dispatch's per-session form keeps that form as its origin.
  Two role topics do not distinguish the same message for one holder, even across projects; the comparison grants no access to either copy.
  An unreadable recorded copy leaves the message kept unless the stream independently proves that copy is gone.

- The drain of a kept role lane looks for no hand-off of the kept message, so a message that is kept, sent again and handed to a Legion daemon can reach the agent a second time once a session claims the role.

- With `ENVOY_LISTENER_SOURCE_CHECK` on, a stored copy stands for a message that the listener keeps, hands over or sends to a live holder only where a session's reader takes it and its key makes the id that it lies under (`underAnothersKey`, `bus.MsgIDKey`).
  So a copy with a forged source does not stand for it, nor an agent's copy under a key of Dispatch's, nor one with other words under a daemon's outbox key.
  The keep, the drain of a kept lane and the send go on under the next id, where another message is answered as one under the first id is.
  A program that plants one copy after another under each next id holds the send up to the end of its window; with a message id key, no other program can work out those ids.
  A session's own key and the key of a daemon's notice do not say whose message they name, so another program's copy under one of them answers the send as a key that is taken.
  A host that remembers a key of Envoy's own form drops a later message under it, whatever its storage id: whoever may write to a session's subjects and knows such a key can make the host drop that message, and so can a forged copy that a listener of the stack with the check off relays.
  A hand-over from one session to another and Envoy's own role lane still take a duplicate for theirs without judging its source.

- With `ENVOY_LISTENER_SOURCE_CHECK` on, every reader judges a message's source on the subject it was first published on, taking an origin header only where `bus.OriginHeaderTrusted` allows it; a subject a session may publish must agree with the envelope's destination, and a `role` mark never redirects it.
  Both message routes answer `400` before storing, waking or handing over a request that a reader would refuse, with no Dispatch exception; a route refusal counts none of `envoy_source_messages_refused_total`, whose readers count their own judgments.
  A fleet reading adds the listeners' counts of `envoy_source_messages_refused_total`.
  Compare a count only within one path.
  The publish route judges a Dispatch message that the role service hands to a listener on the subject that Dispatch sent it on (`vouchedSend.origin`), and every other request on its topic.
  The forward and the kept copy carry that subject as their origin, so each later reader judges the same one.

- With the source check on, the listener never writes its own letter to an agent subject: a missing stored notice lane leaves a kept letter or pending handover notice owed, an unkept letter ends with one ERROR, and a session name with no notice subject cannot hold back the role.
  The [operator's conditions](infra/docs/gcp-dispatch-inputs.md#nats-routing-replicas-and-consumers) must hold before the check changes.

- A message stored on the broker's lane or the notice lane reaches a session only under its writer's id form (`native.LaneMessageIDAllowed`), read with JetStream's header syntax and judged by the subject it is stored under (`copyrules.LaneMessageRefusal`).
  Its raw header block must be one JetStream itself reads as written: canonical CRLF lines up to its first empty line and nothing after it, one `Nats-Msg-Id`, and no header a direct get adds.
  `ENVOY_NOTIFICATIONS` keeps each `Nats-Msg-Id` for its whole retention, so the stream applies each key once and a replay aimed at a lane stores nothing.
  The id form checks shape, not the writer, since a listener's or a host's NATS user may still publish on the lanes until their grants close them.
  A lane re-read that fails is retried until the handler's last try (`lastTry`).
  At that try the durable path gives up without waking the session, and its WARN says so.
  The session's own consumer still holds the copy for delivery when the session next runs.
  `internal/copyrules` imports no NATS package, so every reader that copies a message to a session can judge by the one rule.

- The secrets broker writes the wake it owes a session in the transaction that ends the session's request, before the wake's first send, and the row holds everything a repeat must keep: three random ids that no session can know before the wake is stored, and the path of the first send (`internal/cipher/wake`, the table `session_wakes`).
  A repeat takes the row's path and never the broker's present setting, since the lane and the agent subject know a message by different ids and a wake sent on both would reach its session twice.
  The broker cannot look at the stream, so its setting names the lane only where the deployment has seen the stream store it.

- A role's holder is a session, and its claim names the holding process: a relaunch takes the role back once the old process stops renewing it.
  A role message goes only to the holder, never to the role topic's followers, and the holder's own echo is dropped.
  A claim carries a holder epoch that a change of holder raises, as the raise after a restore does, and that never goes down or repeats for its role; one that a build without the epoch granted has none until its holder renews it.
  Envoy carries the epoch so that Dispatch and the daemon can check a former holder's effects against it, and each listed Envoy route refuses an older stated epoch as `superseded`.
  A registration compares no epoch where it ends a session's claim of a role that its token may not hold: that is the token's rule, and no effect of a holder.
  An answer carries a claim's epoch only where it names that claim's holder, so an edge listener tells no epoch of a holder it hides.

- A role claim closes publication admission at the bus update boundary before returning from its bounded write.
  If the close precedes admission, no later callback can publish; if admission precedes the close, an unanswered write may still take effect.
  A known nonwrite stays a failed attempt even while a guard reread is unfinished and cannot adopt another attempt's grant.
  Recovery outside genuine compare-and-swap conflicts requires this attempt's own grant; conflicts keep their separate retry and revision rules.
  Primary permanent refusals keep their status and no retry advice; recovery and cleanup errors remain diagnostic and do not choose the status or machine-readable code.
  An uncertain role-topic removal fences a current topic-present interest row even when a successful role reread finds no holder or another session.
  The fence rewrites the row unchanged at a newer revision and adds no absent topic.
  If compensation instead observes absence, one counter-silent ownership recheck within the remaining cleanup budget permits restoration only for a clean same-session holder.
  This is bounded compensation, not an atomic rollback across the role and interest buckets.

- A session's state comes from its last registration alone, and the reapers and role resolution read nothing else.
  An `unresponsive` session keeps its claims, and messages wait for it.
  The send route, the registry read, the session list and the durable's decision on a copy stored for a session with no entry within the gone horizon also probe its relay subject, and one rule reads the probe beside the entry (`judgeSession`, `cmd/listener/session_reading.go`): such a session is `unresponsive` while a plugin of it answers the probe, though the reapers still read it gone; `stopped` only while the probe meets no responders or silence, a probe the server accepted that nothing answered (`bus.ErrNoReply`); and neither while the probe fails, a probe never published among them, which the routes answer `503`.
  The session list probes for one second in all, so it also calls a session `unresponsive` that it had no time to probe: nobody knows that it stopped.
  The durable asks a failed probe again after another wait while the deferral cap has a slot for it, and otherwise decides the copy as one for a stopped session, so a failed probe loses no hand-off and no wake.
  A session whose entry stands is never `stopped`, and Dispatch's issue claim, which reads the registry read, reads that probe too.
  Where the private-project rule can hide a session, an unopened Legion registry is an unread agent entry, not evidence that the session has none.
  The list bounds its agent-entry reads separately from its relay probes, so an unanswered candidate cannot consume the probe time of a candidate whose entry was judged.

- While the deployed stream captures a key's lookup lane through all of its attempts, a send that names its `idempotency_key` takes one message id for its copy and every hand-off of it, and its retry asks the stream what that id stored before any probe or decision (`bus.Client.StoredUnderID`, `lookUpKeyedRepeat`), so the send attempts of that key choose no second destination.
  That lookup is a publish that the stream refuses and a core subscriber of its lane still receives, so a program with the hosts' shared NATS login (`natsgrant.Host`) can store a message under the id before the send does, and every retry is then answered `503`: every other login that receives the lookup is a listener's own (`natsgrant.ListenerHost`), so the gap goes when the shared login is retired.
  A retry finds an earlier build's retained hand-off on the same hand-off subject only within the same `bus.MsgIDKey` namespace.
  Caller-owned keys have the `envoy.caller.` prefix, while publisher-owned IDs remain raw.
  Compatibility reads never fall back to raw caller-owned IDs.
  Within that namespace, a key an earlier build handed off can still store a session copy or a hand-off to another agent of the role.
  While the lane is not captured, a keyed send makes no lookup and its hand-off takes the earlier build's subject-specific id in that namespace, so the key is deduplicated as an earlier build using that namespace deduplicates it.
  A retry stores a second hand-off on the same subject in three cases alone.
  An earlier build serves the retry of a key this build handed off, during the rollout that first brings this build or a rollback below it, though not in the other order.
  A narrowing of the deployed stream takes the lane after this build handed the key off (`docs/architecture.md`, "Session state").
  Or the message-id key (`ENVOY_MESSAGE_ID_KEY_FILE`) is mounted while a listener of that earlier build still runs, whose hand-off then carries an id that this build does not look up.
  A rollout between two builds that both carry this rule stores none, and the daemon's answer loop, the reader of a hand-off subject, records a question once for its project, identity and role token, where an Envoy message's identity is its envelope's dedupe key and a Dispatch message's is Dispatch's own, so a second hand-off stored for a key delivers once.
  Both keyed-ID lookups retry only `bus.ErrDuplicateInProcess` within the existing request deadline.
  The retries remain body-free lookups and acquire no publication charge or new budget.
  A lookup that cannot settle after that positive earlier-attempt evidence answers `503` with `maybe_stored` and the earlier-attempt prefix and outcome, even when a later lookup is denied.
  A send whose target the private-project rule hides or cannot place asks once and takes that evidence as no copy, since no copy stored for such a target changes its answer.
  Without that evidence, an unanswered lookup remains not-sent and a denied lookup keeps its `403`.
  An unreadable stored copy returns generic client text under its existing prefix, status and uncertainty code, with the full cause in the server log.
  When the answer hides a holder, a separate warning retains the full cause and the request record keeps safe text.
  Late-frame settlement errors keep their separate diagnostic text.

- A session's interest row is deleted only once the session is gone, save a row this build cannot decode, which a removal of every topic deletes: a removal that empties a row stores it with no topics.
  Every registration stores the session's own agent subject, so a row with no topics is a session that follows nothing, which every reader that decides delivery takes as no row: it names no listener that owns the session's direct messages.
  So a row missing while the session is not gone is one the bucket lost, or one this build could not decode, and a rebuild of the session consumer's filter holds on it: the filter stays and no pull starts until the row is stored again or the session is gone.
  The hold sends the session's next registration to the full path, which stores the row: the unchanged path decides from the listener's copy of the bucket, and a copy that missed the loss would keep the row unstored and the hold open.
  The hold also writes the session's entry back unchanged, and while it lasts the relay takes no unchanged entry for news: of all writes of the entry, only a registration and those that move its registration time or its claim time end its wait early.
  A consumer that another listener makes late writes the same entry, so it does not wake a held relay, which would start no pull without the row.

- A listener trusts a kept registration for 15 minutes, less a part of 5 minutes that follows from the session's id, and the first heartbeat after that takes the full path, which reads the consumer and sets a wrong filter right (`registrationTrustedFor`, `cmd/listener/registration_memory.go`).
  The listener judges the change that its watcher reports and not the entry that stands when the report comes, so an entry that went and is back already counts as gone (`listenerDeps.initRegistrationMemory`).
  Where the listener writes the entry again before its watcher has reported another listener's delete, its copy can go from the old entry to the new one with no departure, and then only the end of the trust has the consumer read again.
  The unchanged path itself needs the session's entry and its known-session record, so a hub that is silent on either refuses the heartbeat on both paths, and the listener reads neither in `listenerDeps.hubAnswers`.
  Where only the repair of a change that came during the registration fails, the heartbeat can still be answered `200`, and the listener does not keep that registration (`listenerDeps.keepRegistration`).
  So a filter that a late update makes wrong unseen stays wrong for at most 15 minutes and the wait for the next heartbeat (90 seconds) while the hub answers in that time.
  Events published meanwhile on a topic that the filter lacks do not come back to the session.
  A late update can also bring back a topic that the session has left, and then the session's client is sent the events on it until the filter is set right, and answers them `done` without showing them.
  The bound costs each live session one full registration in 10 to 15 minutes: about eleven requests to the hub beyond an unchanged heartbeat's, which are nine reads (two of the stream, three of the consumer and four of the stores) and a write each of its interest row and its known-session record, both past their refresh ages by then (`store.InterestRefreshAge`, `session.KnownSessionRefreshAge`).

- A session is told of mail that expired unread by the lost message itself, not by the stream's first sequence, which passes a quiet session's place with nothing lost.
  The listener records each old message a session still owes on that session's known-session record while the stream holds it, since a consumer's floor moves past an expired message as if it had been read, and nothing afterwards can tell the two apart.
  It keeps one message for each set of facts the access rules read, with the sequences of the next ones behind it, and judges the session's access only when it tells, so a project made private between the two is neither told nor lost.
  Those sequences say whether anything else was at stake when that message is lost: where nothing was, no later doubt about the set brings a second notice of the same loss.
  Those facts hold what the event asks of its reader (`session.ExpiryAsks`), because delivery waits where it cannot answer a question yet, and a record that kept only the projects would tell of a message that delivery still holds back.
  They say that the event names another session but not which one, since a set for each session would grow the record with every agent that writes, so the walk reads them again for a recipient that the message names.
  An earlier build writes no such part and drops it from each record that it rewrites: without it, the listener waits while it cannot read which projects are private, or while a project is private and nothing recorded the session's own, and otherwise tells as that build does.
  With the source rule on, the walk skips a message whose claimed source or topic it would refuse and records no loss for it.
  Where the walk has not seen each message after a session's position, as when messages left the stream before it read them, the stream's first sequence speaks after all: a notice that can be wrong is better than a loss that nobody hears of.
  A message that leaves the stream with no answer of the session is a loss, whatever the relay's record or the consumer's position says of it; only a message that a rule withheld from the session is none.
  A withholding speaks for one delivery, while the server takes an acknowledgement of any delivery for the whole message, so a message that was handed out before goes on the record as owed, with its new delivery, before a relay shows it again.
  While the listener's store of those records is not open, the relay shows the message at once, since the store can stay so for long, and the record takes it once the store is open.
  A listener ends a mark on the record by what the bucket's leader holds, since its own copy can be behind the listener that wrote the mark.
  A message that is still stored is sent, not told: where the server has removed a session's consumer and no resume record of the stream says what the session has read, the next consumer starts no later than the oldest stored message that the record names as owed.
  The bucket's leader says what that is, and where it does not answer, no consumer is made, since a consumer never sends what lies before its start.
  The walk records nothing for a session once the record of its move permits the delete of the old consumer, since the new side delivers its mail and nothing on the old side says what it has read.
  Until then the move can still go back to the old side with the old consumer's place, so the walk counts the session's mail as before.
  When the session comes back, an open set from its new place on stands for the mail that the walk has passed meanwhile, so a loss of that mail is told too.
  One listener walks the stream for every session, and the walk's place and its lease hold the server's time, so a listener whose own clock is wrong neither passes mail early nor takes the walk from another.

- A session can still be told that mail may be missing which it had answered, among others in these orders:
  the relay ends between the question and the judgement, so the position proves nothing, and a set stays open behind the answer that stood on the record;
  a relay made the consumer again and carried the earlier start, a later relay started on that consumer and heard the answers, and a set from before the new consumer stays open, since no one proof covers both parts;
  another listener's relay took over before the last one here had finished, and the session answered a message there;
  or a relay held 256 separate ranges of answers and so did not remember a later one, the record's own write for that answer had failed, and no proof passes its message.
  The judgement of a running session tells it so in the second and the fourth order too, and in the third as long as that relay stands.
  In the first, its next judgement asks again.
  Two losses are not told, each of a message that the listener or the socket withheld.
  In both, its relay still stands, and the message has not reached that relay again when the listener asks: a running session's next judgement owes the message once that relay waits for it again.
  In the first, the acknowledgement was lost after `Ack()` returned no error.
  In the second, the withholding's own write and its acknowledgement both failed, and the relay's own proof passes the message.

- A relay that sends a frame again on the same delivery, as after a pause, names the sending in `Envoy-Relay-Sending`, from 2 on, and an edge socket's withheld answer names the sending that it withheld, so a late one about an earlier sending settles nothing, while the session's own `done` counts for every sending.
  While a release rolls, an older relay or socket names no sending, and a withheld answer then counts for the last one.
  Two sockets of one session can differ in access, so the host's word on a sending outranks a socket's withheld answer to it: after the host's `received` that answer settles nothing, and where it came first, `received` puts the message on the session's known-session record as owed until the host's `done`.

- A handover gives a replaced session's mail only to a session whose known-session record names the same principal as the replaced session's.
  A replaced session with no record gives no access: its handover waits with nothing copied, and the successor is told, until a record shows that link or the handover's life ends.

- The lookup of the sessions that replaced a session joins three places, and asks each again for every session that it finds, since a chain can change from one place to another with each session.
  They are the listener's handover records, the last list entry of a session that gets its mail from the read service, and, from the first move of a group of roles on, the links that the role service writes for the claims that it grants.
  The listener decides with the read service's own rule whether a handover in a list counts, so that both lead to the same session.
  A session on the new path is the person or service that the rights in its last list entry name, whatever it last registered as.
  The record of its moves counts before that entry, as for a direct message.
  A successor that is missing in the answer has its reply refused for good, so where one of the three cannot be read, or who serves a group of roles, the lookup is unavailable and never a shorter chain, and Dispatch has the reply tried again.
  Where nobody has ever written who serves a group, and no place of a move stands in the log, the role service has no link, and the listener does not ask it, so such a stack does not depend on the service.
  The service links two sessions of one principal alone, so its word is enough for a session that has neither a list nor a known-session record; a list or a record that names another principal still takes a session out.
  Where the listener knows no principal of the asked session, it takes the service's one answer for the whole chain and asks no further, since only the service compares the principals of its links.
  For an edge, and for a caller whose token lacks a private project, the lookup reads no list.
  The listener's own records also decide what such a caller may see, and a list can name newer rights than they do.
  A listener of some projects alone does not ask the role service either, since a chain can name sessions of other projects, and Dispatch asks no such listener.

- The listener's copy of the role claims serves lists; every act on a role reads the claim from the bucket, since the copy can lag it.

- No log line of Dispatch's server holds a name that a person or an agent gave to a document.
  The access log forms the path of its own lines after their route.
  The handler of every other logger (`serverlog.NewHandler`) puts a placeholder for the slug in each topic, address and error of a line.
  A slug without its address reaches no handler's rule, so a line names a document by its id.
  A component's id is its note's file name: an error of an import names one only for the source's page, and the log gives such a failure by its cause.

- The listener's log holds no text of a message: no summary, no payload and no value that a decoder could not read.
  The names of topics, roles, repositories, checks and statuses stay, and so do the ids of messages and sessions.
  A log line gives the error of a JSON decode through `contracts.DecodeFault`, which says what is wrong and, where the decoder names it, at which byte, because Go's own error quotes the number, the character or the time it stopped at.
  A number from GitHub that `internal/contracts` reads (`nestedNumberString`) is `not-a-number` where GitHub sent something else, because one that is absent or null reads empty, and a suite whose App id is empty counts as one that can hold a head (`contracts.GithubSuiteCanHold`).
  The exception is a value that `githubIdentityValue` reads for the lines `github delivery identity`, `github published` and `github recorded`: where GitHub sent text, the line holds that text, its credentials masked and then cut by `githubLogBodyField`.
  The tests hold this in the delivery harness (`newListenerDeliveryHarnessOver` in `cmd/listener/main_test.go`): the messages of `listenerTestEnvelope` carry a marked summary and payload, and the harness refuses a line of its log, read from debug up, that holds a mark.
  So a new line of a delivery is held once a test reaches it with such a message.
  A line that another logger writes, such as the webhooks' or the CI repairs', needs a test that gives that log to `requireNoLogText` (`cmd/listener/log_text_test.go`).

- The listener writes its log in three ways: through `logging.New`, whose lines are JSON, through `eventline`, whose lines are JSON too, and through the standard library's `log`, which `slog.Default` and the command `raise-holder-epochs` write through too.
  Each masks every credential whose form `internal/credentialform` lists: `logging.NewWithWriter` and `eventline` in the writer of their lines, and `main` with `logging.MaskText`, before any line can be written.
  No mask finds a token that a cut left shorter than its form, and a mask reads the whole of a line under the lock of its log.
  So `logging.NewWithWriter` writes at most the first 4 KiB of each text and 16 KiB of each list, whoever sent them, and `logging.MaskText` at most 16 KiB of a line, each masked before it is cut.
  A value of a type keeps its shape, with each text and list inside it bounded so.
  One that is still over 32 KiB of JSON then leaves its type and length alone, since a cut through its JSON would hide the base64 of a credential from the mask.
  An entry that does not fit in the 16 KiB of its list is left out whole, with all that follow it, and the line says how many; so a long list inside a list can be left out as one entry.
  `eventline` bounds each text of a line and of a handed record in the same way before it queues them, because the queue holds 4 MiB, and a text whose length a caller chooses would push the lines of others out of it.
  A text over those 4 KiB that is the base64 of a credential keeps its length alone, since no mask finds a form in base64 that has lost a part of it.
  A shorter one is whole when the mask of its line reads it.
  The listener keeps less of a text of a request, and masks and cuts it with `credentialform.MaskCut`, which reads the first 16 KiB of it and no more: the path, host, method and `User-Agent` of a request, what a registration supplies (`callerText`), a value or a header from GitHub (`githubLogBodyField`), the broker's answer (`excerpt`) and a name (`store.DiagnosticName`).
  `keptFailure`, which keeps both ends of an error's text, masks the whole of it first.
  Three texts are cut and not masked before it: the workflow file and event that `internal/contracts` logs where a subject is too long, the consumer names' answer in `internal/bus`, and the key id of a token in `internal/oidc`.

- The operator creates the buckets in `bus.CopiedBuckets`, since recreating them under running writers loses writes the old bucket acknowledged.
  A missing copied bucket is named on `/healthz`, and the listener answers 503 for writes that need it.
  The known-session bucket is the one the listener can serve without, and a session's own entry then decides who may change the session.
  Where that bucket cannot be opened, or its first read fails, the listener tries again by itself, after longer and longer waits.
  The [infrastructure bucket command](infra/docs/buckets.md) owns operator creation and recreation, and `bus.EnsureKeyValue` creates a copied bucket only on a fixture connection.

- A head's CI records are listed from the stream's leader (`bus.KeyValue.StoredKeys`), and no end marker of a new watch is taken for the end of such a list.
  A watch made while a write replaces a message can deliver its end marker before that key, with no error.
  A list that is refused, cut or late is an error and no empty list.
  A leader that cannot open the block that holds a message still lists its key and finds no message there, so a head's record that it lists and does not read is an error (`bus.KeyValue.GetListedFromLeader`) and no absent record.
  A named-record write and a pending job entry check a first missing read against that leader listing before creating, since a server that cannot load its subject index can accept a create over unread data.
  Once the leader has listed the key, no failure of the read after it counts as a missing record.
  Where only a server that knows no leader answers, a record that a direct read did not find is created all the same, since the leader judges the create; a write onto records already held creates none.
  A record write that the leader refuses reads the record again from the leader, since another server's copy can answer for a record that the leader cannot read.
  Where no leader answers that read, the write reads from any copy again, and creates nothing.
  Before creating a CI record, its writer also refuses a listed but unread pending-job entry for that commit, so a retry can still take the pending attempts.
  The read of that entry after the create takes in a note that arrives in between.
  Where that read or its write fails, the record stays without those attempts, an ERROR names the entry's key, and the delivery is not retried for it.
  A later read of the re-run's jobs from GitHub can place them, but not for a job that the verdict rule leaves out.

- A webhook for several pull requests at one commit continues past an unread record and writes the healthy records, then returns the unread error for retry.
  An overflow-marked record's bound (`contracts.ErrCIRecordBound`) permits the delivery to continue, but never masks an unread record or pending entry.
  A storage-size refusal remains retryable 503.
  A webhook that names no pull request finds its records in the listener's copy while that copy follows its bucket, and else asks the stream's leader for them, since the copy can then lack one.
  A webhook naming its pull requests needs neither, since it knows the key of each record.
  Beside an unread record, a copy that starts may not complete its read, so on that path too the healthy records take the event before the unread error is returned.
  Where the request to the leader fails otherwise, the webhook answers 503 without CI-record writes, and tells no session; redelivery can apply it.
  The scan of the webhook marks goes on past each message that the leader lists and cannot read, and reports their revisions (`kvwatch.ScanWritesSince`).
  A record that is written again during the scan moves behind the scan's place, so the scan goes on until the leader holds nothing newer; three watches past the newest write at its start it ends all the same, so writes that never pause do not keep it going, and the next read starts after its last one.
  Every other scan of a bucket leaves an unread key out with no error (`kvwatch.ScanExistingKeys`, `kvwatch.ScanFilteredKeys`), because it reads many rows for one answer: the role claims that a starting listener scans, each list of agents, merge states and redelivery records, and the CI records that Dispatch's watch of them reads each time it attaches.
  Each time that watch attaches without such a key, it names the key in one WARN (`kvwatch.ScanOnUnread`), and a later write that adds to a record marks its issues.
  In a quiet bucket the watch never says that it has delivered everything beside such a key.
  So once it has delivered nothing for the scan's time limit, the scan asks the stream's leader for a later record, and for each listed key that did not come.
  Each page of that list has the limit of a bucket read for itself (`bus.KeyValue.StoredKeys`): keys that expire between two pages can make the list ask for a page again, and a large bucket has to get through all the same.
  Where the leader reads none of these and at least one of the keys is unread, the scan ends with what was delivered.
  A record that the leader does read is still on its way, and then the scan fails (`kvwatch.ErrScanTimedOut`).
  So it also fails where a healthy record lies behind a block that the server cannot open, since a watch does not go past one.
  A caller whose own time ends by that limit fails too: the route that lists an issue's Legion agents, which gives the whole read the two seconds that are also its scan's limit, and a request that releases a session's role claims by a scan, whose budget is shorter than the scan's ten seconds.
  Two scans fail beside an unread row (`kvwatch.ScanFailOnUnread`): the one before the purge of old interest markers, because another server can still hold the row whole and a purge deletes its copy too, and the one of `envoy-listener raise-holder-epochs`, because that command exits 0 only when every claim has a new epoch.

- A read of a listener's copy waits for each key that the leader lists, and asks the leader once for the record of a key that its watch did not deliver.
  Where the leader cannot read that record, the read waits for the key no longer, and one WARN names the bucket and the key.
  The copy then keeps a row that it already holds for the key, and else follows its bucket without one (`kvwatch.Watcher.Unread`).
  A read also waits for the newest record of its keys, and where the leader cannot read that one, for the newest that it can read.
  It asks the leader for the first record after the last one delivered, which the server finds past a damaged record, so a large bucket costs no read of each key.
  The server answers alike where it cannot open a block there, and then a healthy record behind the block holds the read open by its own key, which was listed and did not come.
  So a copy of a bucket whose every record is damaged is complete and empty, with one WARN for each key.
  A webhook that names no pull request passes over a CI record that the copy lacks for that cause.
  A session whose record the copy lacks for that cause is not taken for an ended one, so a role stays with it (`session.SessionRegistry.RefreshNewestFromLeader`).
  A role whose claim the copy lacks for that cause is not granted to another process of its holder's session by the claim's age (`store.Registry.RoleClaimUnread`).
  A registration is refused with 503 while the leader cannot read the session's interest row, and it still renews the session's entry, so the session stays live and keeps its roles (`edgeTopicHold.renewThroughOutage`).
  A known-session row that the copy keeps for such a record can be older than the record, so it shows the session to no caller from whom a session may be hidden: a lookup of the session answers 503, and a list leaves it out (`session.KnownLook.Unread`).
  A caller who may see every session gets the old row.
  Beside an interest row whose record the leader cannot read, every CI delivery counts as followed, so its receipt and its reference are published (`store.Registry.CaughtUpInterest`).
  No chunks are collected beside such a record, since another server can still hold it whole, and the copy of the role leases names its role with a value that nobody can decode.
  A copy that starts while a healthy record lies behind a block that the server cannot open is not complete, and is not served until it has that record or the leader holds it no more.
  Where nothing healthy lies behind such a block yet, the copy is complete, and its watch brings no later record.
  So each probe of the stream asks the leader for a newer record of the copy's keys while the copy is without an unread key and the stream is ahead of it.
  Where the copy still lacks that record at the next probe, two seconds later, it stops following and is read again, and that read is not complete without the record.
  Such a copy is served for its stale bound of two minutes, as after a lost connection, and then no more until a read of its bucket completes.

- After its scan, a read of a listener's copy of a bucket waits for the newest record of its keys, as the stream's leader names it.
  After a gap past its scan's end, or at its scan's end when that newest record is older than the last one in the leader's stream state, when a record newer than the read's start ended the scan, or when that state came from another server, the read lists the keys that the leader holds (`bus.KeyValue.StoredKeys`).
  A list takes nothing off the wait for the newest record, since an older record of a key pays for that key in the list.
  The leader's stream state is taken as current.
  A server that is behind and wrongly calls itself the leader can end a read early.

- The topology provisioner owns `envoy_private_projects`; Dispatch alone writes one key per project that is private or turns private, and the completion marker `synced`.
  Only a person's act removes a project from it, and the list can make a project private in Dispatch's database, never public: a restore of the database from an older backup must not open a private project.
  What a person writes into it by hand counts as a switch to private, except an empty value or a JSON object: those, an entry with the NATS server's headers, and one whose header block has any other form than JetStream's own, are entries that Dispatch did not write (`bus.ForeignEntry`).
  A listener reads such an entry, a deletion with those headers too, as a private project until Dispatch's next pass, which changes nothing in the database for it and puts what the database says in its place, with one WARN that names the key.
  A switch's revision never stands for another switch, also after a restore, and no switch changes its state: that a key's switch is missing is the only sign that the database lost it.
  Every listener but an edge listener and the listener beside Dispatch holds requests and mail to the private projects their broker token names from a synced listing.
  Callers without their own broker token, including the listener's shared bearer, name no private project; Dispatch's verified principal keeps access for its lists, claims and sends.
  Before its first synced listing, a listener treats a missing or unsynced bucket as absent and reads no project as private, because there is no complete list to enforce; only Slack messages wait for the list, as the item on Slack below says.
  With `ENVOY_STREAMS_OPERATOR_MADE=1` it is unknown instead, from the first read: the hub's operator makes the bucket, so its absence says nothing of which projects are private.
  A refused read is unknown even before that listing, and a missing, unsynced or refused bucket after it is unknown until another synced listing.
  A completion marker that the NATS server wrote, or that holds no time in the one form Dispatch writes, in UTC in RFC3339Nano, is unknown at every read, until Dispatch's next pass writes it again (`bus.PrivateProjectsMarkerCounts`).
  The role service judges the marker by the same rule, and says of no project that it is public without one that counts.
  An unchanged stream may reuse the list for less than 3 seconds after its last full read; the next 2-second refresh reads every key again, and after a failed full read each refresh does until one succeeds.
  The last complete list serves for 30 seconds from the moment the listener last asked the stream's leader and learned that nothing was written since that list, also where the full read then fails: Dispatch answers `200` to a switch to private only after the project's entry stands.
  Where the stream moved and the full read fails, or no leader answers, as on a client of a server that knows none, the 30 seconds run out, and the listener then refuses acts for projects the token does not name.
  Both times count by the greater of monotonic and wall time, so a slow read or a suspended process gives no list a younger age.
  A list that goes on through failed reads shows no refusal, so the listener repeats its WARN on them every 30 seconds.

- The topology step (`envoy-infra topology apply`) gives a store that carries an identity (`topology.Store.CarriesStreamID`: `ENVOY_MAILBOXES`, `envoy_private_projects`, `envoy_session_records`, `envoy_transfers` and `envoy_fanout`) its `envoy_stream_id`: with the store when it makes one, and once and in place where the store has none.
  It keeps an identity that stands, and each metadata key that starts with `envoy_recovery.`, which an operator's recovery writes beside a new identity.
  The four streams of role mail get theirs in the same way.
  Where two steps make the store at the same time, the identity of the first stands.
  Where two give one to a store that has none, the later write stands.
  The next step keeps it in both cases.
  For such a store the step takes the configuration from the stream's leader alone, and updates it only where that leader has led for a minute; until then it reads again.
  A member that is behind can answer with the configuration from before the identity was given or replaced, and one that has just come back can lead before it knows what the cluster decided meanwhile.
  A recovery and this step never run on a stack at the same time: the update sends back the whole configuration that the step read, and JetStream takes no condition with it.
  The identity is always random, never derived from the store's name or creation time.
  A recovery gives a store a new identity in place, so a derived one could bring back the one from before the loss, and a reader would hear of no loss and pass over messages.
  A random one costs a reader at worst one more full read.
  Once this step has run on a stack, no older one may run there: an older step removes each metadata key that its row does not declare, with no exception for the identity and the recovery's keys.
  Where that happened, the next run of this step gives a fresh identity, and until then a reader that needs one refuses the store.
  No command writes an `envoy_recovery.` key yet.

- The topology step makes the two buckets with the records of the role groups, and writes the first record of each group, only where a person says that the hub gets them for the first time (`first:envoy_role_groups` in `ENVOY_COPIED_BUCKET_REPAIR`) and no other store of the role service stands.
  After a group has moved to the role service, a new record that names the listener gives its roles a second holder, so a loss of both must never pass for a first time.
  A run over one set of servers therefore makes the other stores only once the records are written: a store that stands without the two shows that they are lost, and the word can stay set.
  A run that makes the two looks for all of the others for that, also those that its `--set` leaves out.
  On a hub with two sets the run for today's servers sees only the two, so there the word is taken out after the first run.
  Until the records are written, `KV_envoy_role_groups` carries `topology.RoleGroupKeysMetadataKey`, since a listener takes a store without it and without a record for a lost one and serves no role.

- A private-project listing reads each key that the stream's leader lists from that leader (`bus.KeyValue.HeldEntries`).
  It takes a key from another copy of the stream where the leader cannot read it, or where only a server that knows no leader answers the read.
  Another copy counts only once it delivered the leader's last sequence: a copy that is behind can hold a deletion from before the project's newest private switch.
  It counts only where nothing was written to the stream during its watch: a write removes the entry that it replaces, and a copy that catches up can lose a private switch before the watch comes to it.
  NATS puts each watch on a copy at random, and a watch on a copy that cannot open the block of an entry never reaches the last sequence, so a listing makes up to three watches of a second each.
  The reads of the listed keys end after 6 seconds, so that the watches fit into the 10 seconds that a listener gives a listing.
  Where no copy reads a listed project or the completion marker, the listing is a failed read, never a complete list with that key omitted (`bus.UnreadKeysError`).
  A failed read after an absent reading, a missing or unsynced bucket before the first synced listing, leaves no list at once.
  theorem-session's watch, in another repository, also reads the bucket, by its stream info and stream message get alone (`natsgrant.SessionWatch`, `cmd/cipherd/README.md`), and makes no consumer of it.
  When its list is complete, and how it reads a key, is in `cmd/cipherd/README.md`.

- Every listener but an edge one and the one beside Dispatch holds requests to the private projects their broker token names on `/v1/roles/set`, `/v1/roles/set-if-holder`, `/v1/roles/{role}`, `/v1/messages/publish`, `/v1/interests/subscribe`, `/v1/interests/unsubscribe`, `/v1/sessions`, `/v1/sessions/{session_id}`, `/v1/sessions/{session_id}/successors`, `/v1/registry/{session_id}` (stopped sessions included), `/v1/interests/`, `/v1/interests/{session_id}`, `/v1/legion/agents`, `/v1/legion/agents/sessions/{session_id}`, `/v1/legion/agents/roles/{role_token}` and `/v1/messages/send` (stopped sessions and the Legion hand-off included).
  Wildcard interests stay accepted, one for the records of every project such as `notifications.dispatch.record.>` among them; an explicit private-project topic still requires that project.
  The relay judges each outgoing frame against `envoy_private_projects` and the session's replicated registration entry, including the envelope on its own agent subject.
  Whether a list, a send or a role check shows a session goes by the projects that session's token named, refused ones included, and its caller is judged by the projects Dispatch still allows the caller's token; neither reads a check time.
  An unbound caller cannot refresh a hidden role claimant; a successful claim's answer omits private topics the caller cannot name and topics it cannot judge.
  Registration continuity is checked before a refused private-topic registration changes stored topics, roles, consumer filters or recorded scope.
  While the known-session store is unavailable, a registration that would remove stored private scope is answered 503 with `Retry-After: 1`, and so is one with a broker token that the session's own entry does not name.
  Other registrations keep the store warning.
  That refusal writes nothing to the session's entry, so it ends when the store opens or, where the store never does, two hours after the entry's `updated_at`, which a repair of the session's consumer does not move either; the session is then admitted with the warning, as a new one is.
  A registration with a broker token that is refused for a topic is answered 403 there too, and changes nothing.
  Where the session's entry does not name its caller, the answer is that 503, whatever the topic.
  Unsubscribe and session or interest deletion treat a hidden session as unknown and leave it unchanged.
  A broker caller's own-session mutations require registration continuity; the shared bearer keeps administration of visible sessions.
  An unavailable optional known-session bucket permits own-session claims as registration does, with the existing warning and no handover.
  A claim that would remove stored private scope, or whose scope loss cannot be judged, still answers 503, claims no role and keeps the stored projects; a late refusal retains the refresh's registration time and machine.
  A present unreadable record answers 503 and a mismatched key or person answers 403.
  A public send or publish names a hidden source with its session id alone, including a stored duplicate, and returns no older text on that source's authority alone.
  An edge listener ends a socket when its next token check returns a different effective list.
  During a Dispatch outage its existing token path can retain access for up to 25 minutes; no edge listener is deployed, and its freshness rule must be repaired before deployment.

- Before a registration changes anything of the session (its entry, its consumer, its relay, a role claim it releases or renews), the listener reads the session's known-session record from the bucket's leader (`session.KnownSessions.AdmitRegistration`).
  Three registrations write before that admission, and none of them changes the recorded principal.
  The renewal through an outage (`edgeTopicHold.renewThroughOutage`, `cmd/listener/project_scope.go`) first checks from the session's known-session record, and from the session's entry where the record names no key or cannot be read, whether the caller may register the session (`registrationAuthorityInOutage`, `cmd/listener/mail_authorization.go`), and records no missed renewal of the session's roles for a caller that it answers 403 or where the entry names another caller.
  The other two are first judged as the admission would judge them (`session.KnownSessions.JudgeRegistration`).
  A registration of another principal clears the record and names there the entry that stands, by the admission token (`scope.registration`), so a refused registration reads an entry with another token as a later registration's (`session.UnnamedRecord.Precedes`, `listenerDeps.storedUnderWay`, `cmd/listener/private_projects.go`).
  Where the cleared record names no entry, because there was none or because the read failed, each entry stored since counts as newer.
  That sign counts for as long as a registration can take, by the listener's clock, since one that fails in between leaves the record without a principal.
  An edge admission says until its registration ends that the entry may be missing (`edgeAdmissions.admitUnstored`), so a refused registration counts it as a sign of a newer one (`narrowRecorded`).
  A role claim counts as newer only once it has landed: it then counts as the edge admission's next turn (`edgeAdmissions.admitClaim`), or, where a registration of the session is under way there, once that has ended (`edgeAdmissions.admitClaimedMeanwhile`).
  One that is refused does neither.
  Before the 503 `private_projects_unknown` answer a listener that is not an edge checks who may register the session, by the session's record and, where that names no key or cannot be read, by its entry.
  It refuses a caller that may not with 403, or with 503 `known_record_unreadable` where the entry does not name a caller with a broker token.
  Where the record cannot be read, a broker token that the entry names still has the session's entry and roles renewed.
  Where the entry cannot be read either, a caller without a broker token whose request needs the list changes nothing (`subscribeHandler`).
  The missed renewals are recorded then, for such a caller only where the listener's own copy of the entry does not refuse it (`listenerDeps.copiedEntryRefuses`).
  Every other `503` of the route that comes before the renewal of the session's roles records the missed renewals too, but not for a caller whom the listener's own copy of the entry refuses, at the one place that writes it (`registrationRefusals.refuse`).
  An answer to that outage renews nothing for a caller without the session's own broker token, the shared key included, whose request itself needs the list, for a topic or a holder epoch that it states, while the session's known-session record cannot be read either.
  That check reads the session's record and then its entry, and each read takes at most a quarter of the time that the request has left when it starts (`outageReadShare`), so the session's own token still gets its renewals after a read that nobody answers.

- The listener beside Dispatch (`ENVOY_NO_SESSION_CONSUMER_GRANT`) takes no broker token, since its start refuses broker authentication beside the setting, and relays no session.
  It reads the listing of private projects to judge what a Legion daemon may get (`visible.JudgeHandOff`) and what a message says of its sender; as a static NATS user it reads none, and then a sender is its session id alone.
  It serves its lists, role and session reads, claims, publishes and sends to Dispatch alone.
  With `ENVOY_DISPATCH_ENDPOINTS=on` it takes a missing or unsynced bucket for an unknown list from the first read, since a private message that a Legion daemon has cannot be taken back, and its start refuses an nkey seed, whose user may not read the bucket.

- An ordinary listener's relay holds a session by its registration entry in the session registry, which every replica reads through its own watch-fed cache, never by what the replica that took the registration remembers, since one task relays every session consumer of a machine; a credential another replica writes takes effect on a replica once its cache receives it, and the registry is eventually consistent by design rather than fenced to the leader for each frame.

- An entry and a known-session record keep two facts of the access token apart: the projects it names, and those among them that Dispatch refused its person at the last check.
  Who may see a session goes by the projects its token names: the lists, the lookups, a role's holder and the sender details on its messages.
  So an agent stays hidden with its project when its person loses that project.
  What a session receives goes by those projects without the refused ones.
  The projects, the refused ones and the time of the check are written as one value (`session.TokenProjects`), and the two questions have a type each in `cmd/listener` (`sessionScope`, `mailAccess`).
  `mailAccess` holds two lists, which `visible.Reader` takes as `Projects` and `TokenProjects`: `receives` says of which private projects the session gets messages, and `named`, every project its token names, only whether a result or a notice of a public project is shown to it.
  A caller is judged by the projects Dispatch still allows its token, except about its own session: a token that names the session sees it where one of the projects it was issued for is one of the session's.

- Mail uses the oldest original Dispatch project check that Cipher supplied with that registration or landed role claim, and that check counts for nine minutes.
  While it counts, private frames of a project the session may not receive are dropped; once it no longer counts, or where there is none, every private frame is given back and waits.
  The one exception is a message on a role that the session still holds, whose own project is private and not one the session receives: it is given back, not dropped, until the session's next registration releases the role and the takeover copies it to the role's kept lane (`sessionRelays.judgeCheckedFrame`).
  The registration writes a takeover record before it releases the role, so the message reaches the role's kept lane also where the session stops cleanly before the message comes again, up to 30 seconds later.
  One reading of the session's entry and of the list of private projects decides both that the message is withheld and that it is given back, since an entry that changes between two readings would drop it (`privateCheckedWithholds`).
  An entry recorded without a broker token names no project and needs no check, so its private frames are dropped.
  A cache hit, heartbeat, preliminary role refresh or renewal starts no new project-check age, and a refusal keeps its own time.
  Wildcard interests remain accepted, and each frame is judged at delivery, so public mail continues while private mail waits.
  A stopped session's followed-topic wake uses its last recorded projects without the refused ones, whatever the age of their check, so a member can be woken to register again.
  A stopped session whose last credential was no broker token, or of which nothing is recorded, is woken as a running one without a token is given its mail: by public projects alone.
  An unknown private list or unreadable stopped-session scope postpones an undecidable wake until redelivery; the original message remains in the session's consumer.
  The listener beside Dispatch raises no followed-topic wake; shared listeners see the stopped rows and judge them with their private lists.

- A listener that is neither an edge nor a host's (`ENVOY_LISTENER_ROLE=host`) writes a takeover record before it frees a role that it serves and that nobody then holds: in a release, in a registration that releases a role, and in a pass of the role claim reaper (`recordFreedRoles`, `cmd/listener/role_release_record.go`, and `store.Registry.BeforeRolesAreFreed`).
  The sweep then copies to the role's kept lane what the former holder had not read, as it does after a claim that takes a role from another session.
  Without the record such a message is lost when the former holder stops cleanly, since no relay of that session then reads it.
  Where the record does not store, the role stays with its holder, unless its name is too long for any record (`bus.ErrTooLarge`).
  A registration and a release then answer `503` with `Retry-After: 1`, and the reaper counts the claim as skipped and comes back to it at its next pass.
  That error gives its cause in words alone, except for a full stream, so that no route takes a refused write of the record for the store's own answer to the release (`releaseUnrecordedError`).
  A release writes one record for all its conditional deletes, since each of them frees the same grant of the same holder.
  A release that has no claim of the session to delete writes none.
  A record whose release then fails stays, and copies nothing while the former holder holds the role, and neither does the record of a holder that claims the role again.

- Before it frees a role, the role claim reaper looks whether the holder left a message of the role unread, since each record costs the sweep passes until the record ends, and a holder that read everything needs none.
  It lists the mail of all sessions once in a pass that frees a role, and reads the former holder's own subjects from that holder's read floor on.
  Where nothing says how far the holder had read, each message of the role on those subjects that is still inside its keep time counts as unread.
  A look that fails, or that does not end within 30 seconds, counts as an unread message too.
  The look reads the holder's consumer, so the pass first asks whether the listener's grant allows that (`holdsConsumerGrant`).
  Where it does not, as at the listener beside Dispatch, or where no answer says so, the pass looks at nothing and writes a record for each role that it frees.
  Else the server and the listener would each log an error for each role where the grant refuses the read, and the pass would wait for an answer at each role where none comes.
  After a list that failed, or a look that ran out of time, the pass looks no more and writes a record for each later role, so a bus that does not answer cannot hold the pass for 30 seconds at each role.

- A session that moved to the native path can still hold a role that a listener serves.
  No listener knows what that path brings the session, so each message of the role after the last place of the session's old consumer counts as unread.
  The next holder can then get a message that the session has read, as it also can after a claim that takes the role from that session.

- Four kinds of message of a role that a listener frees get no copy.
  The first is one of a role that an edge listener or a host's listener frees, since neither writes a takeover record: the grant of a host's listener is the one that the sessions of its host share, and it refuses the record.
  The second is one whose keep time is over.
  The third is one of a claim that the reaper cannot read and deletes, since such a claim names no holder.
  The fourth is one of a role whose name is so long, about 3,900 bytes, that the subject of its record passes the bound of the bus (`bus.ErrTooLarge`), since a record that can never store would keep the role for good.
  A role message that is stored after the reaper's look and before its delete of the claim gets no record from that pass either.
  That concerns only a claim that a live session handed back, since a message to the role of a holder that went silent is kept and not forwarded.

- The listener filters automatic sender metadata before storage by the destination's allowed private projects.
  A copy stored for a successor or daemon can remove more of the existing stamp for that destination, and never restores details the original stamp did not have.
  A project topic or role allows its project; a direct agent destination allows the projects whose mail the target may receive then; public and team topics and public roles allow none.
  Each redelivery, role forward and socket delivery carries the stored stamp without a new decision at each reader.
  A stopped Legion agent's handoff uses its project's subject, and a direct destination with no current mail scope permits no private metadata while the message itself still arrives.
  A sender working only for private projects outside that set, or whose scope cannot be judged, contributes only its session id; private roles outside the set are omitted.
  The publisher's HTTP response applies its caller's visibility independently, and the message's authored text is unchanged.

- An entry or a known-session record that records no scope, one an earlier build wrote or rewrote, is held as a private project's the token does not name while such a project exists, so a rolling deploy fails closed rather than open: each carries the time of the write that recorded its credential, which an earlier build's write leaves behind.
  A role claim of a session by a token that neither proves the session's own key nor is one that a registration accepts in its place is refused before it changes anything (`roleClaimHidden`), and one whose session another person's registration has taken since is refused before it takes the role (`refreshedClaimAdmitted`).
  A role claim with a broker token records its credential only once it lands, on the entry and on the known-session record, so a stopped session is judged by the token that last claimed with it.
  A broker token that names no project leaves both with no scope recorded, so of all claims only a service's records a session as one of no project.
  A claim without one leaves the credential of the session's own registration as it is; only where the session has none does the claim record its own, on the entry alone.
  The record says whether that credential was a broker token, which a clean stop copies from the entry; where an earlier build wrote the record, the principal that registered decides.
  A claim writes on the entry only while the entry carries the admission token of the claim's own refresh and no claim with a later refresh has recorded its projects there (`session.SessionEntry.ClaimedAt`), so a later claim that is refused in the end takes nothing from it.
  Each refresh has a time of its own there: it stamps a later one than the entry has, and an edge's renewal during an outage stamps none earlier.
  Its first write on the record goes ahead only while the entry names it as the last claim that did.
  A claim and a clean stop write the record also where it holds their scope already, so that a claim which read the entry before them loses its write and reads the entry again.
  A registration writes such a record later or not at all, so a claim that wrote reads the entry again, copies the scope put there since, and puts topics back only over its own write.
  It leaves a record that names no person then: the registration that cleared it records itself, and until it has, the record names the entry that is being replaced.
  The late own-claim check judges the authority of the refreshed registration even when no private project is lost, and both of the claim's known-scope writes keep that checked identity through compare-and-set retries.
  New registration tokens bind their nonce to principal and registration key; old opaque tokens stay readable and name nobody, so they prove no caller where no known-session record does.
  A clean stop judges its conditions on one live revision, copies that revision's credential and admission token onto the record only while the leader still holds that revision, whatever registration the record names, and deletes that same revision, fenced on it, so the record always holds the scope of the revision deleted and never an older revision's over a newer registration's; a claim whose record write comes after that delete writes nothing, since the stop copied the scope the entry then had.
  A broker token's entry with no scope recorded leaves the record with none, since what the record named before can be more than the session had left.
  An answer built from a record shows the record's fields only to a reader the record's own scope shows them to, whichever registration decides whether the session is shown, and a session's interest row, while it has one, decides which publishes count it as a recipient in place of its record.
  The list, registry read and send authorize the same recorded snapshot that supplies their metadata or delivery capabilities, before title filters, relay probes or keyed-repeat answers.
  A remembered heartbeat is shown only where its own registration's scope is visible, and a stored hand-off names its actual recipient only where that recipient is visible.
  A list's directory and title filters judge only a session the private-project rule shows the reader, so no answer tells whether a hidden session matches them.

- An interest row's `updated_at` names no registration, and a registration under a private project or the interest reaper can have written a heartbeat there.
  So the row, and the answer to a role claim that carries it, give it only to a reader from whom the private-project rule withholds no project, and give 0 to every other reader, the session's own token included.
  The answer to a subscribe carries the row too and keeps the stored time: where a registration under a private project wrote the row, only the session itself gets that answer.

- A known-session record's registration metadata changes only through one write, which takes one registration's scope, title, capabilities, topics and time together from one read of that registration (`KnownSessions.write`), so the record shows nothing of a registration its scope would hide.
  The record carries no stable id of the registration it describes, so the write takes two registrations as one where they record the same scope and projects and, where it read the registration's entry, that entry's own title and capabilities; two registrations alike in all of these keep the first one's topics under the second one's scope, and where neither records a scope, as after a cleared principal, the projects are not compared, so the same holds across projects for a record that stays unscoped and fails closed.
  Only a full registration adds a topic to a record it can read, with one exception: a refused registration, or an edge listener's pass, that took a topic off the row and stored it again (`store.TopicRemoval.Restore`) gives it back to a record whose own projects allow it, while the row holds it and whatever entry the session has by then, since a registration's own reconcile can have read the row in between.
  A record with no scope, and a topic that the listener cannot judge by the record's projects, get nothing back (`listenerDeps.allowedByRecord`).
  Any other write moves the record's time only where the record's scope covers the registration it writes for (`KnownSession.covers`), a record with no scope counting as covering, since the private-project rule already holds it as a private project's the reader does not name; a write that records another registration's scope replaces every field with that registration's or clears it.
  A write that leaves the record with no scope keeps its other fields, since such a record is shown to no reader who is held to projects.
  A role claim that wrote its scope over a record and then finds a newer registration's entry copies that entry's scope onto the record as it then stands.
  Where nothing but an expiry write came in between, it first takes back what its own first write changed, the scope, the title, the capabilities, the topics and the start of each topic, so the record keeps the topics that the registration found on it and did not write again.
  Every other field stays as the record has it, and no start comes back where the session has come back from the native path in between, since that return begins the account of its topics anew.

- Beside those writes, every write that changes a known-session record's topics sets them to the record's ∩ the interest row's, reading the record from the bucket's leader before the row and both again when the record moved (`KnownSessions.ReconcileTopicsWithin`): every topic on a record came from a registration that wrote its row first, so a topic the later row read lacks was removed; the write touches no other field but the time, and a record's own topics count as evidence only where a registration's full write or a verified copy of the same chunk generation wrote them.
  A write that changes the interest row moves the known record's revision, since a registration's write is fenced on that revision and the record does not mirror the row: an interest change whose removal took a topic off the row, or named one the row no longer holds, writes the record even where its topics stay as they are, and a registration whose own row write changed the row writes its record even where its bytes match the record its admission read, so a registration's write held behind either meets a new revision.
  An expiry-only write may move that fence only with the same full registration source and an uninterrupted origin chain whose previous revision matches the stored compare-and-swap header; an interest, scope, heartbeat or registration write still breaks it.
  Only the leader entry that a read took carries the header that proves that chain.
  A read whose chunk hydration followed a newer head proves no origin.
  Admission reads the head again within its context, at most three reads in all, and answers the retryable `503` when the head moves under each.
  That removal's write, and an interest change over a record past the 10-minute refresh age, moves the record's time where the record is inside its 30-day retention and its recorded scope covers the session's entry (`KnownSession.covers`); without a recorded scope, extending its time could retain metadata whose registration no credential establishes, so it keeps its time.
  Where the scope does not cover a registration, a token that may see that registration misses only its newer details, and the record can age out of its 30-day retention.

- A refused registration that took a private project's topic off the session's interest row stores it again only where it then finds the entry of a newer registration, and an edge listener's pass only where it finds the session's entry.
  A session that stops before that look loses the topic from its interest row and from its known-session record until it registers the topic again.
  It is not told of messages on that topic that expire unread in between.

- A full registration that presents a key always writes the session's known-session record, since it records a new proof there.
  An unchanged heartbeat leaves the record as it is, and so does a registration without a key that finds the record right.
  A late role claim can write its scope on the record after a newer registration has stored its entry, and where the session leaves a topic before the claim reads that entry, the record then holds no topic.
  A registration with a key has then lost its write of the record to the claim, so it is answered `503` with `Retry-After: 1`, which asks the client to register again after one second.
  One without a key is answered `200`, and the record stays so until the session's next full registration.
  That needs one that was admitted before the claim was recorded on the entry, since a listener with the list of private projects refuses it after that.
  Where the claim's write gets no answer and its next try finds it stored, the claim does not write the same scope again: the record then lacks the session's topics, and only the one that the first write replaced still names them.
  The claim puts them back from there where its second look finds the scope of a newer registration.

- Each listener operation attempts its required reconciliation within its remaining budget before selecting its answer, carrying the monotonic fact that its row may have been written across registration reconnects, replans and entry-write failures.
  An already-spent request budget can prevent sending forced repair before its `503`; the operation acquires no new budget or detached repair.
  An absent, undecodable or unopened known record never suppresses the terminal missing-row judgment of a refused private-topic registration, which creates no record.
  An uncertain removal or failed filter repair applies that same typed judgment's cause and delivery through the existing hold and credential-narrowing path while retaining its original retryable `503`.
  A registration runs the same reconcile once its record lands, a standing record and a terminal lost answer included, within its answer's final deadline.
  Identity protects a standing record but does not establish success after an uncertain write or a write since admission: a `200` also requires the admission revision still at the leader after the row mutation, then a read-only full leader record in the same bucket incarnation whose validated ordinary-source origin is newer than that admission revision, containing the requested topics still present in the leader row, without re-admission or replacement of that standing record.
  A revision that only expiry-only writes moved past the admission proves nothing, since a writer admitted at or before it can still cross that chain and replace the record's topics.
  The settled permanent-refusal warning/`200` and unopened-known-store exceptions remain; required maintenance still precedes response selection, and optional proof metadata shares the earlier of its own timeout and final.

- Over a record whose chunks are gone, admission, principal clear, reconcile and a clean stop's touch use the head's own fields, its scope, principal, key thumbprint and proof hash included, with topics and newer-build fields only from a full copy read before the leader read matching revision, bucket epoch and chunk generation, and no topic otherwise, since a manifest's view can carry a wildcard no registration followed.
  Replacing unreadable metadata owes one loss notice under that record's revision; expiry evidence, like topics and newer-build fields, comes only from a verified full copy, never the manifest's view.
  Over a chunked record whose checksum-valid body this build cannot decode, admission and principal clear use the readable manifest's own principal, key thumbprint, key holder and proof hash for key continuity.
  They take no topic, expiry evidence or newer-build field from that body.
  After a damaged record's principal is cleared, the admission keeps its missing-topic-history fact across same-source expiry-only retries without restoring a loss notice another writer confirmed.
  A record whose manifest cannot be decoded either holds no identity.
  The known bucket's leader confirms its creation time before admission and before these writes.
  The gap between that check and a revision-conditional write assumes the operator does not delete and recreate the bucket while an admitted writer can still finish.
  No listener recreates a copied bucket, but operator provisioning is not an atomic write fence.
  `RegistrationBucket` checks the incarnation after the write for optional proof metadata, not as a pre-write fence.
  A full registration admitted over unreadable metadata replaces it only at the exact admitted revision, using its supplied complete record and no unverified layout for chunk deletion.

- An unknown-outcome removal attempts forced reconciliation within its budget before returning `503`, including remove-all, administrator DELETE, named removal, private refusal and edge prune; a conclusively empty remove-all replay does not force a known-record write.
  An attempted repair that also fails can leave stale known topics beside an empty row under its truthful `503`; a later held registration whose own reconciliation also fails can retain that stale metadata until a successful reconciliation.
  A successful removal whose required reconciliation fails keeps its existing 2xx answer with WARN and can likewise leave stale known topics until a later successful reconciliation; it is not changed into a `503`.

- Only a registration creates a known-session record: over no record, or a delete or purge marker, an interest change and a clean stop write nothing, so a handover from a session with no record stays pending rather than refused.
  A first registration's write held behind such an interest change is fenced by the registration's own reconcile once it lands.

- A removal takes no topic off an interest row that the session followed again after it, on the same listener.
  An unsubscribe that names an ordinary topic sends no write later than `listenerSendRequestBudget` after its request arrived, or after its caller went (`unsubscribeContext`).
  An unsubscribe with an empty list, which takes every topic off, and one that names role topics alone keep the longer bound of a stop (`stopRequestBound`), so a late one can still empty a row that was followed again, or hand back a role that was claimed again.
  A write of the row that got no answer can still land and take topics off it, so until the row moves the session's next registration or role claim writes the row even where nothing changed, and the heartbeat's unchanged path is closed to it (`store.Registry.RemovalUnanswered`).
  The registry forgets such a write at the next one, once it is older than `store.InterestRefreshAge`: a registration then writes the row for its age, and a session silent for that long takes the full path, unless `ENVOY_SESSION_LIVE_WINDOW` holds it live for longer.
  The registry's record of such writes is one process's, so another listener of the session, or this one after a restart, is not held to this.

- A Slack message waits unless the listener holds a fresh synced private-project list, or the static user's empty one: a Slack subject names no project that can independently permit its channel.
  That holds for every session, one without a broker token too.
  The followed-topic wake of a stopped session does not wait: it holds none of the message's text, and the relay holds the message itself for the woken session until the list stands.
  A frame is Slack's where its origin or its topic is a Slack subject (`visible.Copy.OriginFamily`), since the listener can store a copy without its origin, and one whose topic cannot be read counts as Slack's.
  Where no synced list ever comes, as without Dispatch, such a frame is lost when `ENVOY_NOTIFICATIONS` drops it, at 72 hours, and its session is not told, because the expiry record waits by the same rule.
  A recorded frame's origin family is a fact, not an admission decision, so live delivery and expiry use the same private-list rule.
  An earlier build's record has no origin family; until a synced list stands, the reader holds that unknown family as it holds Slack.
  The record of a message on a private subject has none either, and the rule for private subjects judges it at once.

- Every Dispatch process, whatever its roles, writes `envoy_private_projects` with no lease, since a process that serves requests must compare the two stores before it serves them.
  A pass that needs a full comparison reads the keys before the database and writes or deletes each key only over the revision it read, or a first write over no delete that is newer than its list, so a slow pass undoes no newer key, and the next pass writes what another process's write kept it from writing.
  An unread project key can hold a private value or a public project's deletion marker, so an incomplete list stops every project write, restoration and completion-marker write.
  A key that only another copy of the stream gave is whole, and the pass writes it again over its own revision: a deletion as a deletion where the database says that the project is public, and a key that no switch changes with the bytes that it holds, whether a switch explains it or not.
  Otherwise each reader that asks the leader would go on failing there.
  Any other deletion that is not shown to be Dispatch's own is written again too, since a reader that checks it refuses the whole list.
  These writes come last, the deletions that are not Dispatch's own before the entries that only a copy gave, because all writes of a pass share one limit and none of them may keep a private project off the list.
  The other writes of keys that only a copy gave come just before them, after those of the keys that the leader gave.
  A key that another writer moved during the pass confirms no wait for its project, and a write that only stores an entry again and gets no answer holds up no wait for another.
  A leader that cannot open the block of a deletion does not answer the first write of a private project over it, and stores nothing more.
  The other copies store that write, and the next pass finds it at a new leader.
  A leader that cannot open the block of a key finds no revision for it and refuses each write over the revision that it has, so the key stays as it is and the pass logs it.
  The completion marker waits for such a key unless the database calls its project public.
  Dispatch logs that the bucket holds the private projects only where the marker stands for the pass's own comparison, since an operator reads that line before a new listener starts.
  The pass writes the marker only over the revision that it read, and writes it again where it lacks the header of such a write, holds no time or is the NATS server's.
  A deletion without the header of Dispatch's conditional write, such as one by hand, is not shown to be Dispatch's, so the pass does not leave it, although the leader gives it.
  Where the database says that the project is public, the pass writes the deletion again as its own.
  Where the database does not have the project, the pass writes the key again as that of a private project, and warns with the key.
  Dispatch never deletes a project, so the database lacks one after a restore from an older backup, or where somebody deleted by hand a key that never was a project's, such as a mistyped one.
  Nothing in the bucket tells the two apart, and private is the safe side: the key makes the next pass create the project as private.
  A deletion that the NATS server wrote and the leader gives is the exception: the pass writes it again as its own also where the database does not have the project, since an entry that Dispatch did not write changes nothing in the database.
  A key that somebody wrote by hand without a switch stands for the time at which NATS stored it, so it stays as it is until a switch explains it.
  The writer returns the error naming the unread keys and retries without inventing or replacing a privacy decision.

- For a stopped legacy workload, only Dispatch reads the prior registration from the known-session leader, and only the configured watch can record the exact source and destination assignment.
  The watch puts prior-key evidence on the attested destination Sandbox, not in a request from the pod.
  For a keyed move the leader fences the cleared registration to that destination until its new key is recorded, so a failed write cannot leave the old identity available to register again.

- A kept message of a private project's role stays on its lane while the entry of the role's holder does not name that project, or Dispatch refused the holder that project at the last check, since the holder's relay would not deliver it: it gives such a message back until the role is released, and an edge listener's relay acknowledges it undelivered.
  Every walk of a kept lane holds to that, a handover's and the sweep's.
  As a static NATS user the listener beside Dispatch reads no listing of private projects, so its walks then leave the lane of each role whose project its holder does not receive to another listener's.

- Dispatch answers a switch to private once `envoy_private_projects` has held the key of that switch for 3 seconds.
  Each listener reads the bucket every 2 seconds, so a change of the listeners' interval (`privateProjectsRefresh` in `cmd/listener/private_projects.go`) also changes that wait (`listenersRead` in `internal/dispatch/privateprojects`).
  The role service keeps what it read of a project for 2 seconds (`projectAge` in `internal/rolestore/projects.go`), so a longer time there changes that wait too.
  When the bucket does not hold the key in time, the answer is an error and the project stays private in Dispatch: a failed wait never makes it public again.

- Three gates decide who gets a private record: an ordinary listener's relay by the session's entry, an edge listener's by its own admission, while that entry, without the projects that Dispatch refused, names the same ones, and a relay socket by the token that opened it.
  While the two differ, or name no project, an edge gives every frame of the session back, since a frame it drops never comes again.
  The two differ after another replica's refusal, which narrows the entry alone, and after a registration that this listener admitted and could not store.
  The wait ends once a registration or a role claim makes them the same again.
  An edge removes no GitHub topic of a session while the two differ or the mark stands, since the topic can be one of a project that only one of them names or that the registration adds.
  It judges each topic that it removed again by the entry that the leader then holds, and stores one that may stay again before the consumer's filter follows the row, so that no event of it is lost to a registration that came between (`keepGithubTopicsAllowedSince`, `cmd/listener/project_scope.go`).
  One exception stays: where another change of the session's topics sets the filter from the row in those milliseconds, an event of the topic that is stored before the topic is back does not reach the session.
  It stores one again also where another writer has changed the row since, but none that an unsubscribe through the same listener has named since (`store.TopicRemoval`).
  Where the row changes under every attempt, the topic is out until a registration or a subscribe names it.

- A role claim changes an edge's admission only once the entry names its token's projects, so the admission never runs ahead of the entry on a claim that is refused.
  An admission carries the revision of the entry that it was recorded from, and one of an older revision never replaces it, so a claim that ends late leaves what a newer registration or claim admitted.
  A narrowing of the entry gives the admission the narrowed entry's revision, so a claim that read the wider entry before it does not put its projects back.
  A registration that has not stored its entry yet admits with no revision: it replaces what stands, and its own next admission from an entry replaces it.
  Until that registration has ended, a role claim leaves the admission as it is, whether the claim lands or is refused.
  Once the last registration has ended, the claim's projects become the admission where the entry names them, so a claim that lands after the registration stored its entry leaves the two alike.
  The claim read the entry that the registration replaces, so with the admission set back to that entry's projects both would lack a project that the registration adds, and the edge would drop an event of it that the session may have.
  A refused registration narrows an admission only while no registration is under way and the admission is the one that stood when the refused one was judged, which it tells by a number that each registration and each landed role claim takes anew (`edgeAdmission.turn`).
  It also narrows one recorded from an older entry than the one it has just narrowed: a claim that landed before the refused one read the entry can record its admission after that.

- One function reads the private name for all three gates: whose it is, and whether the text is the event that the name tells (`visible.Copy.PrivateName`).
  A private record that passes is then cut for its reader as its public form is, and in the list of expired messages it is judged by the same two rules.
  For a public one there are two rules: an edge's relay and its socket share one, since an edge passes only its sessions' own projects and holds no list of private ones, and an ordinary listener keeps its own.

- Where no known-session record holds a session's key, the admission token of the session's entry decides which broker token may change the session (`entryRule`, `cmd/listener/mail_authorization.go`).
  That is so while the listener has no known-session store open, and also where an open store has no record of the session, or one that names no key while the entry's token names one: a bucket made again after its loss would otherwise give each session to the first key that comes.
  A caller whose principal or key the token names goes on as with a record.
  Every other caller whose token names the session is answered 503 with `Retry-After: 1` for a registration, a role claim, a deletion or an unsubscribe, and nothing of the session changes: its entry, its roles, its presence record and an edge's admission stay.
  A registration without a broker token is refused 403 there where the entry's token names a key.
  An entry that a role claim alone wrote, or a registration without a broker token, holds no key, so the first registration with a key takes the session.
  A role claim with a broker token marks such an entry as one of a broker token, so it also keeps there which registration had none (`keyless_admission`): another key can still be the first.
  A session that the Legion daemon stopped has no entry, so while the store is missing it has no owner either, and the next key that registers holds it.
  An entry whose token names a principal and no key holds the session for that principal while the store has no record, and holds nobody back where a record without a key exists.
  An old opaque token names nobody, so while no record of the session can be read it lets no broker token in, the session's own included; only while an open store does not answer does a registration still renew such an entry through an outage of the list it needs, where the machine and the projects are the entry's.
  For a registration, an entry whose `UpdatedAt` is two hours old counts as none; a role claim and a deletion are judged by it still.
  The registry judges the entry again inside each write and deletion, at the revision that it replaces (`session.EntryCheck`), since a session can register between the first judgement and the write.
  What such a request does before that write is judged once, so it stands: a registration that passed while nobody held the session has freed the roles that its token does not name, and has written the topics and the consumer's filter, when the entry refuses it.
  A deletion of the interests (`DELETE /v1/interests/{id}`) and an unsubscribe write no entry, and are judged once.
  So a session that registers in the same moment keeps its entry and its projects, but it can lose a role until it claims it again and topics until its next registration.
  A topic that Dispatch alone had subscribed it to comes back only when Dispatch does so again.
  The bus client refuses to read an id that is no key of the bucket, before it asks the leader, and no session can hold an entry under such an id.
  A deletion that has to judge the entry is refused then (`session.ErrEntryUnjudged`), while an unconditional one that a record allows goes on.

- A registration with a broker's token that leaves out a project that the entry or an edge's admission names narrows both once, before its topics are judged, where the listener can read the session's known-session record and the recorded key or proof, or without a recorded key the entry's admission token, allows the registration.
  The entry then holds those of its projects that the token names, those that Dispatch refused among them, and the time of that check, written as one value, and the admission holds the same projects without the refused ones.
  The listener writes the entry before the admission: where a newer registration has replaced the entry, the admission must stay as wide as that entry, since an edge gives every frame back while the two differ.
  So no later refusal or failure leaves the access of an earlier token in place, whatever the consumer's filter still matches, unless this listener's copy of the entry still lacks what another replica has just stored; then the session's next registration narrows it.
  If the narrowing itself fails, the registration is answered 503, and the entry keeps the earlier projects until a retry narrows it.
  While that record cannot be read, a registration that leaves out a private project of the entry is answered 503 until the entry's `UpdatedAt`, which neither that refusal nor a repair of the session's consumer moves, is as old as the session bucket's TTL (default two hours), and is then admitted with a warning.
  An entry left with no project reads as one whose scope nothing recorded, never as a token of no project's, which every token is shown; the write lands only while the entry carries the admission token, the broker-token mark, the projects, the refused projects, the time of the check and the `NarrowedUntil` its first read found, so a registration admitted since, or a role claim's credential recorded since, keeps its own token's.

- A registration without a token says that its session may see no private project only where the listener could read the session's known-session record, or where the entry that it replaces already says so.
  Where that record names a private project, the listener refuses the registration with 403, as it does where the record holds a key, so the session's waiting messages, topics and roles stay for its next registration with a token.
  Where the listener cannot read the record, it admits the registration and records no credential on the entry (`session.SessionEntry.WithoutCredential`): private messages wait, public ones reach the session, and its private topics and roles stay and are left out of the answer.
  In that state the listener refuses a role claim without a token, also of a public role: with 503 while it cannot read the record, and then with 404.
  The next registration after the record can be read ends that state: it is refused, or it brings a token, or it drops the private messages that waited.

- A listener ends a frame that a session may not have only once it has read that its copy of the session entries holds everything stored there before the frame (`storedEntries`, `cmd/listener/stored_entries.go`).
  A session can register through another edge, or another replica of an ordinary listener, and until this one's copy has that entry, it names the earlier projects, and at an edge the admission agrees with it, so nothing else here tells that the session may have the frame.
  A read takes the last sequence of the notification stream first, and then waits until the copy has caught up with the leader of the entries' bucket.
  A frame at or below that sequence was stored before the read, so each registration that was stored before the frame is in the copy, and no clock is compared.
  One read places the frames of every session, so a listener makes one at a time, and no more than one a second.
  A session that follows every project on an ordinary listener has every private project's frames in its consumer, those it may not have included.
  The server hands the listener each of these again until a read places it, and until then the frame holds one of the consumer's 1,024 places for messages that wait for an answer, which is why the wait stays short.
  A frame that no read places yet goes back and is judged again at its next delivery, and so does each frame while a read fails.
  A read names the stream it was made on, and it places no frame that a pull begun after the stream was made anew brings, since a sequence of the earlier stream says nothing of the new one.
  The sequence that the copy covers never goes back under one stream, so if NATS loses messages at the stream's end and gives their sequences to new ones, those count as covered until they pass it, and one that arrives as its session registers can be refused by the entry that the registration replaces.
  The list of expired messages needs no such read, since a message that the session may not have stays on its record and is told once the session may.
  A relay socket holds to the same rule, because the token that opened it can be older than the session's entry: where the entry permits a frame that the token does not, the socket gives it back and closes as with an expired token, so that the session opens another with its newest token.

- A registration that takes a project away marks the entry with the time by which it must have ended (`session.SessionEntry.NarrowedUntil`), and until then an edge gives back each frame that the entry's projects do not pass, since the registration can still add the project that the frame needs.
  The mark is on the entry, so it holds for the edge that relays the session, whichever listener runs the registration.
  Only the registration's own write of the entry takes its mark away, since no other writer can tell whether that registration has ended; where it makes no such write, or a role claim has moved the mark on since, the mark ends by its time, which is the registration's budget and the time that the write of its known-session record has after it.
  A registration that finds the mark of another one replaces it with a later mark that neither takes away, since either can end first.
  The mark ends by itself because a session has at most 16 frames in flight at an edge: under a mark with no end, as many frames outside its projects would stop all its messages.
  A frame that an edge gave back is judged again only at its next delivery, up to 30 seconds after the one before it (`relayNakDelayFor`), so its wait can outlast the mark.
  Each listener reads the mark's time by its own clock: for one that runs ahead of the writer's the mark ends early by the difference, so it can drop such a frame at its next delivery although the registration can still run, while one that runs behind only makes frames wait longer.

- While a project is private, a person who may not see it finds no agent that worked there, by the pairs of session and project in `session_projects` (`access.SessionClause`).
  `session_projects` and `session_reached_projects` are closed to a request, so the server asks about an agent as the tables' owner and gets back ids or a yes or no alone (`store.OwnerReadsAccess`).
  The statement that lists an agent's answers asks about more agents while it runs, where the role cannot change, so there the function `dispatch_session_hidden` reads the tables (`access.HiddenSessionOfRequestClause`).
  Two triggers write the pairs, from the actor of an event and the issue, project or document in its columns.
  Two kinds of acts leave no pair.
  An act of a session for its person names the session only in `actor.act.session`.
  A record such as `step.recorded`, `plan.recorded`, `check_in.reminded` or `milestone.recorded` names its issue in the payload and leaves the issue, project and document columns empty.
  The one on `issue_sessions` runs once for each issue and session, and takes the project from the issue's key, whose prefix `issues_key_has_project_prefix` holds to the issue's project.
  The one on `events` runs for an act of a session on a project, or on a document that belongs to no issue.
  A pair says that an act named the session, not that a credential proved it.
  An unproved act in a private project can therefore only hide an agent, and one in a public project can show the name of an agent that has no pair in the private one.
  The row in `session_projects_filled` says that the pairs of the acts before those triggers are written too; without it, a caller finds no session but its own while a project is private.
  The table has no unique key, so that a write never waits for another's open insert, and two writes at once can store one pair twice: ask whether a pair exists, and never count them.

- An events view whose reader stops seeing a project ends, and its next start says that the replay is not complete, so the page reads again all that it holds.
  The event that took the project away names the project, so it goes only to those who still see it.
  The view reads its reader again before it sends an event that can take a project away, since the database's notice of the change can come later or never.
  That read keeps the epoch of the reader before it, so the notice still makes the view send again what it left out.
  A page that was away learns of the loss from the event log at its resume (`access.LossesSince`).
  The log can hold a loss that the relay has not reached, so each start keeps the changes to private that the log held then, and such an event ends nothing when it arrives.
  A group's change does not record whom it took out, so a resume across one tells each reader outside the group to read all again.
  No event records when a person's limit began, so an open view ends when its reader becomes a limited member, whatever it showed, and a limited member's page reads all again at each resume.
  An SQL statement alone that makes a project private leaves no event either: its readers' views end, but their pages are not told to read again.
  A write of the visibility that a project already has appends no event, since it takes the project from nobody.
  A change of access whose stored payload cannot be read makes the view read its reader again, and ends it only if the reader lost a project, so one such row cannot end every view that comes to it.
  The page is then not told to read again, as after an SQL statement alone, and the server logs the event's id.
  The access notice of the database can get lost, so each process of the `api` role also asks every five seconds, while a socket is open, whether anything is restricted (the job `socket access refresh`, `internal/dispatch/api/access/socket_access_refresh.go`).
  If the answer is yes, or was yes at the check before, each socket reads its reader again, so an open page also learns that the last restriction ended.
  A check that gets no answer keeps the answer of the check before it.

- An events view sends an event only to a reader who sees the event's project and that of its second issue (`contracts.DispatchSecondIssueField`), which needs no statement.
  `step.recorded`, `plan.recorded`, `check_in.reminded` and `milestone.recorded` need a statement even while everything is public, because the issue in their payload supplies their project.
  A step goes also by the projects that its writers name.
  An event of a direct conversation goes by all parties of its post, a message or a comment, as the stored post does (`access.PartyClause`), so a post whose parties are not stored reaches nobody while a project is private.
  Only `message.created`, `message.answered`, `message.edited` and `message.deleted` say what the message is; every other event of a message says what became of it and also has to pass by the parties of its conversation (`access.DirectEventClause`), so an agent that wrote to an agent it may not see learns nothing of what became of its message.
  One that says what became of a delivery to a role (`contracts.DispatchReceiptEventTypes`) needs a reader who sees each project that the role's name gives (`access.ReadsDelivery`), because it tells whether anybody holds the role; the session that the delivery reached reads its own.
  A read that answers with something visible because of a message goes by the same rule: `GET /agents/{session_id}/answers?after=` names an item only for an event that the reader may read, and an agent's conversations stand in the order of the newest answer that they may read.
  A person's mark on an agent goes, for a full member, by whether the reader sees the agent (`access.SessionClause`), and a limited member gets only their own, because the row policies give an event without a project to full members.
  The person who made a mark always gets it at their own sign-in, also for an agent that is hidden from them or does not exist, so that their own pages agree and the two cases look the same.
  An agent of that person gets the mark as every other reader does, whatever scope its credential holds.
  A limited member gets a person's mark on an issue or a thread (`user_state.updated`, `user_thread_state.updated`) only if it is their own, because it tells what that person reads.
  An event that names neither a project nor an agent goes only to a full member who sees every project, as `references.published` and `access_group.changed` do.
  Two such events name nothing of a project: `priority.updated` goes to every full member, and `github_repository.invalidated` to everybody.
  A `role.undelivered` also goes only to a full member who sees every project, because it names a role, which can belong to another project than its event.
  A `result.superseded` does too, because it names two results and not the issue that recorded each.
  So does an event of a type that the row rule does not judge (`store.JudgesEventType`), because nobody has settled which items its payload can name.
  One statement answers for all events of a page that need it (`hiddenEvents`, `internal/dispatch/api/access/live_events.go`), and a view that gets no answer ends, so no event is left out in silence.
  The one exception is a `plan.recorded` that does not decode: a reader who may not see every row does not get it, and only the server's log says so.
  The server cannot take out of such a plan what that reader may not see, and a view that ended there would meet the same event again each time its page subscribed again.

- For a reader who does not see every row, an events view reads which events that reader may see, each event (`ReadEventRowsFor`) and what its events name (`ReadEventNames`) on the request pool, where the row policies can leave an event out: one without an answer there, or gone from the log, counts as hidden.
  The events that arrive come from the relay, which all views share, so such a reader's view reads their content again, one page for all that wait.
  A page's events come from one snapshot, with which event opened a question and whether a post was edited or deleted.
  Other statements read whom `thread_logins` may name, the events that the server reads, which events the reader may see and what the events name.
  A reader who sees every row gets the events as the relay and the log have them, with no statement on the request pool.
  What the events name is still cut to what that reader sees when they go out, because an access change can come before its notice.
  So the view reads whether a project is private and who is a limited member (`access.ReadRestrictions`), and reads its reader again only where one of the two can hide a row from them.
  All views of a process share that read (`core.LaterRead`): a view that asks while it runs waits for the next one, so no answer is older than its question, and at most one runs and one more waits, however many pages are open.
  For every reader, the events that wait for a view go out as one page, which takes these reads once.
  On the system pool an event without an answer ends the view.
  The replay and the catch-up take the positions of their events, and the events that change access, as the server, so a hidden event leaves no gap and a hidden newest event costs a reader none of the older ones.
  The view keeps a few more answers of the server, because the policies would turn them round or take them from a reader who gets them:
  the agents that the reader may not see (`HiddenAgents`), the issues that a recorded plan names, whom an event's `thread_logins` may name to a limited member, which event opened a question, whether a post was edited or deleted, a `github_repository.invalidated`, and a person's own mark on an agent.
  A limited member's page gets the `thread_logins` that the lists of events give them (`filterEventThreadLogins`): only people whom an item of the event's project names.
  A reader read before a project was made does not have it, so the view reads its reader again at its start and at each `project.created`, or it would leave out a new public project.
  A reader for whom everything is public is read again only at a `project.created` that does not say `public`, because a project that the database had lost is made again as a private one (`access.RestorePrivate`).

- The GitHub proxy (`/api/github/rest/`, `internal/dispatch/githubapi`) answers a path that names something hidden with the bytes that GitHub gives for something that does not exist, and a path in a repository that is hidden whole as it does where the App is not installed (`answeredUnseen`).
  It judges a pull request or an issue before it asks GitHub and again by GitHub's answer (`answeredSightOfNumber`): GitHub answers the old name of a renamed repository, and the old number of a transferred issue, with what stands under the new one.

- While no project is private, all readers with no limit of their own share one live view of a Legion board or issue (`legion`, `legion_issue`; `deliveryLiveSpec.forReader`, `internal/dispatch/api/core/delivery_live_hub.go`).
  While one is private, and always for a limited member or a credential for some projects, each person or credential has a view of its own, which all its pages share.
  Before a body is read, and again before it is sent, the hub asks what each subscriber sees.
  After an access notice it asks for every open view at once.
  A subscriber who no longer sees the project of the view gets the refusal of the matching route, and its subscription ends.
  A subscriber whose sight changed otherwise goes on in the view of what it sees now and gets it whole, because a delta from the old view would name what it no longer sees.
  Where access has changed again since the hub asked, that subscriber waits for the next read of the view, as one that joins does: what the hub learned can be out of date.
  The log of the deliveries has the changes of every project, so a subscriber who misses one is told `0` for its position and no time for its last change.
  For a reader who does not see every row, the build of a view reads its cards, titles and waits on the request pool, as that reader (`contentPool`).
  Which issue keys a view may name, what places a card, how many facts an issue's runs have and the priority of an issue, which can come from a hidden one, are read as the tables' owner, because a hidden row would change these answers for a row that the reader sees.
  A view of a reader who sees every row takes no connection of the request pool.

- The reconcile's last error and the time of the last GitHub event can tell of any project, so `GET /api/v2/settings/delivery` gives a reader who misses a project a fixed sentence in place of the error's words, and no time.

- The live view of an agent and each page of its history ask `session_content_visible` before anything goes to the agent (`internal/dispatch/api/access/live_agent.go`, `agent_stream_history.go`).
  That question alone decides, so a limited member gets the history of an agent of their own, as they get its live view.
  A refused reader gets what an agent that does not exist gives: `responding: false` in a view that stays open, and the history's `AGENT_HISTORY_NO_ANSWER` or unsupported probe.
  Access can end while the agent answers, so a page of history and a stop ask once more after the request to the agent, whether it answered or not, with the caller's projects read again (`ViewerAfterWait`).
  A broadcast asks again in the same way after the listener has answered for its sessions, and leaves out one that the sender lost as it leaves out one that is not live (`SeesAgentsAfterWait`, `internal/dispatch/api/core/agents.go`).
  A caller who lost the agent gets `AGENT_HISTORY_NO_ANSWER` for the page and `AGENT_NO_ANSWER` with the cause `no_responder` for the stop, and what the stop took back stays recorded.
  That question reads the caller's projects after each wait.
  An answer from the server's memory is no wait: a read of agents decides again only where the pod reader read the bindings or the series, or joined such a read.
  Where that read fails, the page and the stop stand on the first one while the caller saw every row and its access epoch still stands, so a failed read of access withholds no answer while nothing is restricted, and the server logs the route.
  A read that goes on to the database after its wait, as the lists of agents and the broadcast do, ends with the error.
  After a wait, a read repeats each check that stood before its handler, and a route for full members then answers `RESTRICTED_MEMBER`, for a page of history and a stop too.
  A handler whose path names an issue or a document asks for that row again itself.
  A token sees a private project only where its list names it, so it is refused its own person's agent that worked in another one, which the person's browser opens.
  An open view asks again each time the socket's access epoch closes, which the check above does within five seconds of a change, and waits three seconds for the answer, so it sends nothing more ten seconds after its reader lost the agent.
  The limit of three seconds also covers the wait for another view of the socket that is reading the same reader.
  Where the check before found something restricted, the check closes the epoch before it asks, so the bound also holds while the database answers slowly or not at all.
  The check waits five seconds for its answer, because with a shorter limit it would never get one from a database that needs four, and a first restriction would go unseen.
  Only the first restriction has no such bound: if its notice is lost while each check fails, no earlier answer says that anything is restricted, and the view waits for the next check that gets an answer.
  A view that has ended asks nothing more, so however it ends, it first keeps back its frames that still wait for the socket's writer, and the page's next view gives the new answer.

- An open document's socket reads every six seconds whether its credential still reads the document's project (`roomReadInterval`, `internal/dispatch/api/core/requestkit/server.go`), and waits three seconds for the answer.
  It closes on a refusal and on no answer, so it sends nothing more ten seconds after its reader lost the project, and a database that does not answer for three seconds closes documents that nobody lost; their pages connect again.
  One statement reads the credential's access and judges the document by it (`socketProjectAccessSQL`, `internal/dispatch/api/documents/document_socket.go`), because no row policy holds the pool that it runs on.
  The socket goes by `access.DocumentClause`, as the document's `GET` does, when it opens, at each check and at each stored edit.

- Each of the merge bot's pages judges pull requests by `core.PullRequestSights` and by the rank that the merge bot recorded for them (`internal/dispatch/api/delivery/merge_bot_sight.go`).
  A link to a comment, a review or the files of a pull request counts as a link to it, there as in the GitHub proxy.
  A hidden one keeps its number, head, reason and state, and loses its issue key, its checks and its tests.
  `shadow` judges the pull requests of the day's recorded groups alone.
  It also shows others, from a queue read, an outcome or a group of an earlier day, and may show of them only what a hidden one keeps.
  What the merge bot records once for a whole batch, such as the tests that ran again, tells of each of its pull requests, so it goes where the batch holds a hidden one, also beside a visible one.
  A departure keeps its words where they speak of the departed one alone: its own failure, its conflict, or the layer below it.
  An entry with number 0 is a pull request that GitHub did not name: it counts as hidden for a reader who does not see every project.
  What the merge bot writes on a pull request that was not ready can name any other one and its issue, so such a reader gets no word of it.
  `shadow` gives such a reader no test at all: a landing in front of a group shortens its batch in the later queue reads, and the reads are deleted after 30 days, so no record proves which pull requests a run tested.
  A withheld refusal is a fixed sentence and not empty: `merge-bot-check` reports a refusal without a kind by its words.

- Before a session gets a frame, the listener takes out of its Dispatch event what names a project that the session may not see (`frameprojects.Text.Cut`).
  What the event holds for the servers alone (`contracts.WithoutReferenceProjects`) goes in the last step before the session (`lastFrameStep`, `cmd/listener/edge_frames.go`), after every verdict: at the relay inside the network, and at an edge listener at the socket, because the socket judges the event again by its own token, which can name fewer projects than the registration's.
  Dispatch's event lists and its live socket, a replay among them, take the same out of the copy that they encode (`EventAnswerPayload`, `internal/dispatch/api/core/events.go`), and the stored event keeps it for the reads that decide who may see the event.
  A listener can look up no item and no session, so while a project is private, and at an edge listener always, a frame gives the receiving session its own id and no other session's.
  A `session_id` that must stand is then `""` or `null`, never left out where a reader takes that for "nobody": the controller of a project, the session of a step, the recipient of a delivery.
  On the same condition, a frame leaves out the `attempt` of a `step.recorded`, because the listener cannot count the runs that the session sees.
  In a frame that the listener itself cuts, `holders` and `previous_holders` of an `issue.role_holders_changed` go whole as soon as one holder is hidden, because a shorter list would look complete, and an empty one says that nobody holds a role.
  Dispatch's event lists and its live socket leave out the entry of each holder that the reader does not see, and the message on an issue's own subject is already cut as they are, so a role that only such an agent holds reads as vacant there, to a follower of the issue too, as in the reads of the holders.
  The event stores one holder for each role, so a role with a hidden holder and a visible one can have no holder in the event, while the reads name the visible one.
  A session that a post's own text or address names stays.
  The agent that acted for a person is such a session too, because an `act` has no place for its project: its `session` becomes `dispatch`, without proof, title, directory or token, wherever an actor stands (`contracts.RedactDispatchActors`), and only that agent reads its own id.
  `dispatch` there says that the frame does not tell the agent; Dispatch's API tells it to a reader who may see it.
  An answer of that API names an agent by its id and its kind to every reader of what it wrote, and one layer of the route table takes the `origin` and the `project` of an agent that the reader does not see out of the encoded answer, and the id, the name and the scopes of its token out of an `act` (`hideAgentOrigins`, `internal/dispatch/api/actor_origins.go`).
  The reads that list who holds or held a role of an issue (`role-holder-set`, `role-holder-session-set`, `runs` and `collaborators`, and the v1 forms) leave out each agent that the reader does not see (`SessionHidden`, `internal/dispatch/api/core/actor_origins.go`).
  The list of one session per role is made from the rest, so a role that only such an agent holds reads as vacant.
  The comment about a send that reached no holder of its role gives a cause only in Dispatch's own words, and points to the server's log for any other (`rolesend.Account.Own`), because everybody who reads the issue reads it, and a text of Envoy, of the listener or of a failed try can name the agent that holds the role.
  The Legion daemon of a project is the exception to the rule of ids, because its id holds the project's key: where it stands as an actor, a reader who does not see the project gets the system actor `dispatch`, and `dispatch` as the session of an `act` (`contracts.DispatchAgents.HideOrigins`).
  A field that holds that id and no more holds `dispatch` for such a reader, and so does a sentence that Dispatch writes about the holder of a claim (`core.ActorToldTo`).
  The events view of the live socket takes the same out of each frame, by one question for the events that it sends together, and judges a queued frame again when its reader's access changes.

- The listener's frame also leaves out a `references_changed` entry that names a hidden project in any of its fields or no project at all, and the text of a reply whose source the listener does not know.
  Inside the network, a reply with a quote of an unknown source waits while the session's project check is missing or too old; an edge listener cuts such a quote and passes the reply at once.
  A frame that the listener cannot cut without the list of private projects waits while it cannot read that list.
  A `result.recorded` and a `result.retracted` are of the check's project and of the project of the issue that recorded the result, and a session gets one only if it may see both.
  While a project is private, a `role.undelivered` reaches only a session whose token names each project of its `event_projects` but the event's own, and an edge listener asks for that one too.
  A session without a token gets it where every project of its `event_projects` is public, and the results of a `check.state_changed` by the same rule.
  Where a session's project check is too old, either event waits only if it names a private project.
  While no reading of the private projects is young enough to count, either event waits where it names a project, other than its own, whose messages the session does not get (`visible.Judge`), because a session gets both whole where no project is private.
  Of a `check.state_changed` that does not say where its results were recorded (`result_sources`) it then keeps no result, and a `role.undelivered` without `event_projects` is withheld; an edge listener passes both whole.
  An event that says what became of a delivery to a role goes by the projects that the role's name gives in the way of a `role.undelivered` (`frameprojects.Text.UndeliveredProjects`).
  An edge listener passes it by the project of its event alone, and leaves each delivery in an event as it stands, since it does not know which projects its reader sees beyond those of the frame.
  The role service asks for the projects of a `role.undelivered` and of such a delivery through the record of a copy (`mentionsOf` in `internal/roleservice`), since its push and its wake read no text.
  So there a public project needs no name in the token, and the session that a delivery reached needs the projects of the role as well.
  If one of those projects cannot be read, the message gets no push, no wake and no page there.
  A panic of the code that cuts an event costs that event and not the listener: the session does not get it, and the listener logs its id and type at ERROR.

- The copy of an item for one session or one role names in `protected_projects` the private projects, and those being prepared, that protect the item.
  The list can also hold one entry for the login of whoever gets the copy: `login:` and behind it project keys, sorted and with commas between them, such as `login:ACME,CORE` (`native.LoginEntry`).
  Where there is nothing to list, the copy has no such member.
  A session gets such a copy only if it may see each project listed, also a person's direct message, which is itself of no project; an edge listener asks for each one, private or not.
  A session gets a copy with a login entry only if its login also names at least one project of the entry (`visible.Judge`).
  The entry is for what a limited member writes: it reaches only agents whose login names the project in which it stands, so a limited member cannot use the agents of other projects to learn what those projects hold.
  So only the names in the login count: a session whose login names none of the projects does not get the copy, also where its person is a full member or may see every project, and where the project is public.
  The listener asks this also while no project is private, where it has no list of private projects, and on an edge listener.
  While the listener does not know which projects the login names, the copy waits.
  An entry `login:` without a key is one that no login fulfils, so the copy goes to nobody and waits for nothing.
  The list holds at most 1,024 keys over all its entries (`native.CopyProtectedProjectsMax`), and `login:` is the entry of a copy for which the keys would be more.
  The login of a Legion daemon names no project, so the listener hands a stored message with a login entry to no daemon and stores only the wake of the stopped agent, without the text (`visible.JudgeHandOff`).
  The role service keeps the entry in its record of the copy and asks each later holder of the role by it (`rolelease.MaySee`), and a copy that the fan-out makes has it in its body (`native.ProtectedProjects`), where the catch-up service reads it.
  A copy whose list cannot be read goes to nobody, also while no project is private, so a service that does not know a later form of the list hands out no copy that has it.
  No session is shown the list: the last step before the session takes it out too (`frameprojects.WithoutListenerFields`).

- The layer that shapes the agents of an answer (`hideAgentOrigins`) asks by the reader that the gate read and by each one that the request keeps (`access.KeepReader`).
  Code that reads rows keeps the reader of their statement once.

- Dispatch's event lists cut an event for their reader by the listener's projection (`cutEventPayloads`, `internal/dispatch/api/core/event_names.go`), agents included, and keep each event's authors.
  Legion's daemon starts or ends a child only where the event and the workflow answer give the same actor, so a list that hides an actor alone starts no child.
  The daemon also reads every revision of an issue's history, and refuses a gap and a retraction that names no result.
  So an issue's list keeps the event of a check result that a hidden issue recorded, with the results' ids and without the rest of it, and gives the row `event.withheld` in place of an event of a hidden child.
  It gives the same row in place of an event that says what became of a delivery to a role of a project that the reader does not see.
  `exclude_types` judges that row by this type alone, since a filter on the type behind it would tell the reader what happened.
  An entry of `references_changed` can tell no project: an agent's file, or a question on a project's document in an event that an older server wrote.
  Dispatch looks its item up and keeps it for a reader who sees it, where the listener, which cannot, leaves it out.
  The `attempt` of a `step.recorded` is stored as the run's place among all runs of its step.
  While a project is private, each read counts it again among the runs that its reader sees (`workflowstore.AttemptSeen`), because a count stored for one audience is wrong for another and once a project turns private.
  A reader of every project gets the stored number.

- A page's live socket cuts its events by the same function as the lists (`EventCut.apply`, `internal/dispatch/api/core/event_names.go`).
  It asks one question about agents for all the events that it sends together, since an open page gets an event for each delivery.
  Where such a question fails, the event goes out without what the question asked about, a run of a step with the attempt 1, and the server logs it.
  It leaves out an event of a hidden child whole, where a list gives `event.withheld`: a page takes an event as a sign to read again, and counts no numbers.

- The layer that hides agents' origins (`hideAgentOrigins`) also passes each answer whose declared shape can hold a delivery through a second cut (`withoutHiddenDeliveries`, `internal/dispatch/api/failure_reasons.go`), also a replay of a request key and a read of an earlier time.
  The reason of a failed delivery is stored as the listener or the agent gave it and can hold the agent's title, so this cut writes `the delivery failed` over each `error` and `resolve_error` of an agent that the list of agents does not show the reader (`ProjectVisibleSessions`).
  A delivery to a role of a project that the reader does not see tells nothing of what became of it (`access.ReadsDelivery`): it reads as one that Dispatch keeps for whoever holds the role next (`frameprojects.KeptForRole`), also when a session holds the role, when it failed, and when the project does not exist.
  The session that the delivery reached reads its own.
  Where a read that decides this fails, the cut hides every reason and every delivery that it asked for and logs the failure: the write behind the answer can be done already.
  Where the handler of a read makes a tag itself, and the declared shape of the read can hold a delivery, or can name an agent and is never a file, a reader from whom rows are hidden gets the hash of the text after the cuts in its place, and the layer compares it with `If-None-Match`: a tag made before them changes with a reason that the reader does not see, and stays when an agent becomes hidden.
  A read that can answer a file keeps its handler's tag, since the layer passes a file on without holding it and so could not compare a tag again.

- The sentence that refuses a claim gives the title of the session that holds the issue only to a caller who sees that session (`ClaimHolderFor`, `internal/dispatch/api/core/issue_claim.go`).
  It is judged after the claim's transaction has ended, or on that transaction's own connection, because a second connection taken while the first is held can use up the pool.
  A request key keeps the sentence as it was first sent, so a repeat judges the holder again (`withoutHiddenHolder`), and the row of a command bar's plan keeps a fixed sentence instead.

- A reader who may not see the session that holds a claim or a route is told nothing of that session's state (`RouteRoster.hides`, `internal/dispatch/api/core/roster_sight.go`).
  A roster read for a reader who does not see every agent hides each one until the read has asked about those that its answer shows (`SeeAgentsOf`), so a read that leaves the question out shows too little, never too much.
  Where the context of that question names no reader, the roster keeps the one that it was read for (`RouteRoster.readBy`).
  The read asks with an empty list too, so that a free route and a held one are read by the same steps.
  It asks for each answer that shows a route or a claim of a session, also where the listener lists none of their agents, and by the access that the answer itself was read by.
  The access rule costs by the number of agents that it is asked about, so of the reads that judge a route or a claim only a list that `route_status` narrows asks about every agent (`SeeEveryAgent`).
  The route reads `no_holder`, the claim reads only whether it can be taken now, and the refusal of a claim gives neither the state nor a time of the session.
  A route to a role of a project that the reader does not see reads `no_holder` too, whoever holds the role, and so does one to a role of a project that does not exist, to a reader who does not see every row (`access.ReadsDelivery`).
  Only the session that holds such a role reads itself there.
  While a project is private, a session that Dispatch has no record of counts as one that the reader may not see, also for the person whose pod it runs in.
  A later `takeable_at` would tell when the session was last seen, so such a reader gets none until the claim can be taken.
  The claim keeps the session's id, since an agent can ask that session to release it.
  Whether a claim can be taken, `claim=takeable` and each delivery go by every session, also by one that the caller does not see.

- The recipients that a write's answer names follow what its caller may see, also when the write is sent again (`recipientsShown`, `internal/dispatch/api/core/write_recipients.go`): an agent or a role that the caller does not see is left out, and one that the caller's own comment or message is addressed to stays, without a `session_id`.
  A notice that Dispatch writes within that write is not the caller's own, so a recipient of it that the caller does not see is left out too.
  An agent whose person may not see the item's project gets no copy (`access.CopiesOutOfSight`), so the answer does not name it among the followers, and a role that it holds reads `will_keep`, without a `session_id`.
  Which sessions get a copy does not depend on that answer.

- A notice to agents is cut before Dispatch sends it: while a project is private, an agent that a record places in a private project (`access.HiddenSessionClause`) leaves without its `origin` for every reader, a member of that project too (`access.NoticesWithoutHiddenOrigins`).
  The event's own project and those that the agent's entry names do not count there: the listener judges an agent by them for each reader, and for every other project only Dispatch's records say where the agent works.
  The stored event stays whole, so the API still tells the `origin` to a reader who may see the agent.
  The outbox asks once for a whole batch, and once for each role copy that it sends again, and a question that fails, or that takes longer than `outboxQuestionWait`, takes the `origin` from every agent it asked for, because a batch that waits holds up each notice behind it.
  The outbox's read of its events says whether any project is private, and while none is, it asks nothing.
  The relay cuts a mention, a direct message and each copy of a broadcast by the same rule (`agentFrame`, `internal/dispatch/api/conversations/session_audience_frame.go`): it asks before each send, after the claim of the attempt is committed, and the read of the attempt says whether any project is private.

- While a project is private, the message on an issue's or a project's own subject says what the event lists answer to a reader who sees the public projects and the event's own, and no private one beside it (`tellOwnSubjects` in `internal/dispatch/outbox`, `core.Server.OwnSubjectEvents`).
  The project's Legion daemon, the event store and each other login that reads the stream take those subjects past the listener, so nothing cuts the message for them later.
  The server makes the text with the lists' own functions, so a rule of the lists holds for the message without a second copy of it.
  The outbox asks about the event as the database stores it, since its own text for agents may have lost the project that an author's entry names (`placedNotices`), and the lists judge an author by that project too.
  Where the outbox could read which agents work in a private project, the message says no more than that text: each agent that loses its origin there works in a private project other than the event's own, and the lists hide such an agent's origin from this reader.
  Where it could not, every agent loses its origin in that text, and the message keeps the origins that the lists show this reader.
  An agent that follows such a subject gets this text too, also where it may see more: it reads the rest in Dispatch.
  It gets no `result.recorded` or `result.retracted` of a hidden issue, since the text does not name that issue and the listener gives nobody a result that it cannot place.
  An event that the lists withhold from that reader has no message there, and neither has a `role.undelivered` whose event is of a project hidden from them.
  Where the text cannot be read, the copy fails like a send, because a message without its parent or its blockers would tell the daemon something wrong about the issue: the event is tried again, and the later events of its issue or project wait for it.
  Where one answer for several events fails or takes too long, the outbox asks for each alone with a limit of its own, so no issue holds up the others for good.
  It asks for the first event of each issue or project before any second one, for those with the fewest attempts first, and for none behind one that failed.
  The reads of one pass have one limit together, since a batch that waits holds up every message behind it: an event that they leave no time for waits for a later pass and counts no attempt.
  The outbox reads only the texts of events that are due.
  An event that waits for its next try keeps its place before the later events of its issue or project, unless what it owes (`owed_keys`) does not name its own subject: it has no message there, so it holds nothing back.
  The message is quiet where the whole event is, though the text may no longer say why.
  An event whose stored text the lists can never read has no message there either, so it holds up nothing.
  A copy for one session or one role keeps what the event holds, since the listener cuts that one for its reader.
  The record subject (`notifications.dispatch.record.>`) keeps it too: no daemon reads it, and the event store hides what it holds in its own views.

- While a project is private or being prepared to be private (`store.HiddenProjectSQL`), each copy of an item that Dispatch sends to one agent or one role names the hidden projects that protect the item, in the event's member `protected_projects` (`contracts.ProtectedProjectsField`, `access.ProtectedProjectsSQL`).
  The list is sorted and holds the event's own project too where that one is hidden.
  The projects are those that the database stored for the item: of the `events` row for a copy of an event and for a mention, of the `messages` row for a message, without what its attempts add for the author of an error, and of the `definitions` row for the question that a Define asks the agent that wrote the ask.
  A mention in a comment that has no stored `comment.created` event goes by the comment's own project alone.
  A row for readers of every project (`store.EveryProjectTarget`), such as a reply that quotes Dispatch's own note about an undelivered event, names each hidden project.
  A row whose projects are not all decided goes out with those that are known.
  The list is of the moment of the send, so a retry and a role copy that is kept again read it anew: the outbox reads it with its events, the relay with the claim of the attempt (`agentFrame`), and a Define with the claim of its question (`ClaimSideQuestion`).
  A copy on the topic of an issue, a document or a project names no hidden project, because the topic's own project decides who reads it.

- A copy of something that a limited member wrote also has the login entry, at the end of the list, and also while no project is private (`access.LoginProjectsSQL`, `ProtectedProjects.LoginEntry`).
  Its project is the one in which the thing stands, public or not.
  For a thing of no project, such as a direct message, the entry names each project that its writer sees, and where several limited members stand behind it, each project that all of them see.
  Dispatch writes `login:` alone where no project is left to name, and where the keys would be too many.
  A copy for a session, one for a role and one on the topic of an issue, a document or a project all have the entry.
  The writer of a user's event is that user, and the writer of a session's event is the owner of the session, so an event of a session without an owner has no entry (`access.WriterLoginsSQL`).
  An edit counts for the person who edited.
  `events.caused_by` stores the logins of the people who stand behind an event beside its author (`model.Actor.After`), and one limited member among them or the author gives its copies the entry.
  An event that Dispatch writes itself after a person's write, such as a note on an undelivered post, keeps `system` as its author and stores that person there.
  An event that saves the edits of several people, such as one of a document's version or of a question reworded in it, shows one editor and stores the others there, and so does the notice of an edit.
  A version that an accepted suggestion makes stores the author of the suggestion there too, and an approval that is carried to a new version stays the approver's and stores the authors of that version.
  A controller's feed has the database as its author, so it goes by who wrote the event that its `write.event_id` names, and by the people stored there.
  An event behind which nobody else stands, such as one of a timer or of CI, stores none.
  An event about a question carries the words of several people: who asked, who changed the question's words last, who answered or closed the question, and whose answer was replaced.
  A comment in its thread and a mention there carry the question beside the comment.
  An event that shows a post which another person wrote carries the words of that person too, and of who changed the post last: the comment or the suggestion that somebody resolved or opened again, and the comment or the message that a reply quotes.
  `access.WordsSQL` finds both for a question, a comment and a message, and reads the change only where the post has one.
  One limited member among all those people gives the copies the entry (`access.ShownJoin` and `access.LoginsSQL`).
  The session that asked the question, or that wrote the post, is the exception, because it has its own words already: its copy goes by who wrote the event and by the words of the others, such as a person who changed its question (`ProtectedProjects.For`).
  Words count as the session's own only where Dispatch has tied the session to the person under whom they stand (`access.SessionOfPersonSQL`), because a token can name a session that is not its owner's.
  Words in the session's name under another person, and those of a session that is tied to nobody, count as that person's words, also in the copy of the session.
  Where a full member's answer replaces a limited member's, the copy of the session that asked has no entry and leaves the replaced answer out (`model.WithoutPreviousAnswer`).

- What a limited member writes is stored whether or not an agent gets it, and the answer of the write counts no agent that cannot get it.
  Dispatch judges by the projects that any login of the agent ever named (`agent_sessions.target_project_keys`, `access.CopiesOutOfSight`).
  Where none of the entry's projects is among them, no copy goes to the agent: a mention of it and a message to it fail with a reason, and the recipients of the write leave it out.
  Such a mention ends before Dispatch asks the listener anything, and its attempt names no session, so the writer reads the same of an agent of another project as of an id that no agent has (`endUnnamed`).
  Where one is, Dispatch sends the copy, and the listener judges it by the login that the agent has then.
  A post to one agent that this login does not get is not stored (`refusesPost`, `cmd/listener/private_frames.go`): the listener refuses the send before it wakes anyone, and the attempt fails with the words that Dispatch itself uses for such a session (`listenerwire.NoLoginForPost`), which name no project.
  For a registered agent it reads the login from the registration, and for one on the native path from the agent's last list entry.
  Its own copy of a registration can be behind, so it refuses only by the one that the bucket's leader holds, and where it cannot read that one, it stores the post.
  It asks the rule by which its relay drops a stored copy, so it refuses a post of a private project in the same way, also one that a full member wrote.
  The send route does not refuse a repeat of a post that it has stored, and neither route refuses one for a role, one to an agent for which neither record says what its projects are, one to an agent whose projects were checked too long ago, or one to an agent whose posts another session reads now.
  While it cannot read the list of private projects, it refuses no post either.
  The copy of each of these is judged when it is handed over.
  A copy of an event for a role is judged when it is handed over to the role's holder, so the answer says that the copy is kept and gives no session.
  A mention of a role and a message to it ask the same of the holder that Dispatch finds as of a session that is named directly (`judgedHolder`, `internal/dispatch/api/conversations/resolved_delivery.go`).
  The role's copy says the same whoever holds the role, so the holder's own words are no exception there.
  Where a login of the holder named one of the projects, the attempt names the holder and its state as for a full member.
  Where none did, the attempt names nobody: it reads as kept for the role, or it fails as for a role that no session holds.
  Where the role service delivers, it has judged the login of the holder itself, so the attempt names the session that the service reached.
  `GET /api/v2/settings/new-issue` leaves the session out for a limited member whose messages do not reach it (`access.SessionLoginClause`).

- A limited member, or an agent of theirs, makes an agent an issue's route, or a follower of a question or a thread, only where what they write there reaches it: a login of the agent ever named the project of the item, or, for an item of no project, one that they see (`access.WriterReachesSession`).
  The same holds for the agent that a limited member names for a check-in, which has to be one of theirs (`requireKnownSession`).
  They make a role the route only where its name gives a project and they see each one that it gives (`access.WriterReachesRole`).
  Anything else is refused as an id that nobody knows is, with `400 ROUTE_INVALID`, `400 FOLLOWER_INPUT` or, for a check-in, `400 INVALID_INPUT`, and nothing is stored.
  Whether the writer can open the question, the thread or the issue is asked first, so one that they cannot open is not found, whichever agent they name.
  The route is judged under the issue's lock, and a write that sends back the route which the issue already has passes (`refuseUnreachedRoute`).
  A full member sets any agent and any role.

- The list of answers that an agent reads (`internal/dispatch/sessionanswers`) holds an item that a limited member wrote only where the agent's credential lists one of the projects that the entry of a copy would name (`access.LoginClause`).
  An item also shows the question that it answers, so the same holds for an answer to a question that a limited member asked or changed last.
  The answers to the agent's own questions go by who answered, and by who changed the question last where another person did.
  What an agent gets from a full member names an issue by its title and a document by its name, whoever gave them, because that agent can open the item and read all of it.
  The cursor of the list goes by the same rule: an event that Dispatch has not sent yet holds it back only for an agent that gets the item of the event.
  The statement tests this for every agent, also while no project is private, and for no browser.

- While a project is private, Rewrite and Define give their model no word that the reader asked about in it, unless the text is of that project itself, because other people read what Rewrite writes, and Define builds the same record (`store.ReaderWords`).
  A word whose project is not known stays out while any project is private.
  A person's own list, `GET /api/v2/words`, has another rule: it shows each word whose definition the caller may see.

- A session's copy of an event, as a follower, an asker, an author, a claimant or a session's route, leaves the outbox only while the session's person may see the event's project (`access.CopiesOutOfSight`), because the listener starts a stopped session for each copy and knows only the projects that the session had last.
  Dispatch asks at each try to send, so a copy stored before the person lost the project does not go out, and a person who is let in again gets the next one.
  Where several people were tied to the session at one time, each of them has to see the project.
  A session of no known person, such as one of a service, gets its copy, and the listener judges it by its projects.
  Where the question fails, each copy that it was asked for fails like a send, because a copy sent without an answer would start the session: the event is tried again, and only that session's later events of the same item wait for it.
  A role's route is not judged here, not even while the role has a live holder: the listener judges the holder by the projects of its registration.
  A mention and a direct message have a delivery state and a judgement of their own.

- An edge relay builds the notice that replaces a Dispatch event too large to relay from the event as it has cut it for the session's registration, and names the registration's projects in `Envoy-Projects` on the notice's frame (`publishTooLargeNotice`, `cmd/listener/relay_too_large.go`), because the socket's token can name other projects, and the session may get neither what its registration hides nor what the token hides.
  The relay names the projects also where it cut nothing, so the header does not tell whether something was taken out.
  The socket cuts the stored event for the projects that the header names, builds the notice of the result and compares the two byte for byte (`relaySocket.noticeVerdict`, `cmd/listener/relay_socket_notice.go`).
  Then it takes the header off and cuts the result again for its own token.
  The session gets that event where its frame fits the max payload without the header, and otherwise a new notice of it, whose `size` and `frame_size` count neither what was taken out nor the header.
  A notice of a Dispatch event without the header is from a relay whose cut the socket does not know.
  It goes on unchanged where it is the notice of the event as the socket's own token cuts it, and the socket sends and builds nothing else from the stored event then: two different cuts can leave the same length, so the notice does not show what the relay took out.
  A relay that is not at the edge sends to the session itself, so it names no projects.
  The socket holds any other notice of an event that the session may get, a notice whose stored event it cannot read, and one whose `Envoy-Projects` is not one list as the relay writes it.
  So while a relay and a socket run builds that make different notices of one event, the socket holds the notice and the message stays unacknowledged: the relay sends it again, after a delay that grows to 30 seconds, until the two run builds that agree.
  The message is lost where `ENVOY_NOTIFICATIONS` drops it before that, at 72 hours.

- A hand-over from the role service speaks for another caller, so a listener believes one only where the auth callout guards its subject: where the listener connects with a service credential of its own, to a hub that asks each client for one.
  On any other hub each client could forge a hand-over in another's name, so the listener takes none there, and an edge listener and the listener beside Dispatch, which hold narrower rights, take none anywhere.
  The grants are not enough alone, because a consumer of a stream can deliver a stored message onto a subject that its owner may not publish: the listener also ignores a hand-over whose reply address is not in the role service's own inbox.
  A hand-over that names no complete caller, or a kind of caller that the listener does not know, is refused, and never read as a caller with no limits.
  Nor is it enough that the present connection is guarded, because the NATS client keeps a subscription's unread messages over a reconnect and marks none with the connection that brought it: one that anybody sent on an open hub could be read after the listener is back on a guarded one.
  So each subscription for hand-overs, the one for sends and the one for questions who holds a role, serves only the connection, and the count of its reconnects, on which it was made while the server asked for a credential.
  The listener makes a new subscription, which ends the earlier one, once its reconnect hooks or confirmation retry run on a guarded hub.
  At a stop, a replacement still being installed admits no new hand-over; work already admitted and callbacks held by the current installed subscription can finish.
  Stopping joins any subscription installation already underway before it waits on the installed subscription's close, so retiring the earlier subscription cannot finish shutdown while its replacement still receives.
  Stop also retires that subject's exact recoverable bus registration and joins any binding already underway, so recovery cannot restore new intake after its handle drains, and neither a later registration nor the other subject's is retired by mistake.
  An expired installation wait also closes admission before shutdown proceeds.
  Each subscription's availability is invalidated when its receiving connection ends, independently of later reconnect hooks, so an earlier stalled hook cannot leave a false serving signal.
  The last logged subscription outcome is independent of availability, so an unanswered confirmation cannot hide a later refusal or unguarded-server diagnosis.
  The listener that takes sends also answers the role service's question who holds a role, under a grant, a log and a gauge of its own, so a refusal of the one leaves the other standing.
  It reads the claim and the holder's session at their leaders, and answers a read that failed as unavailable, never as a role that nobody holds.

- A listener calls the role service for its own callers, and states beside each caller its own scope, the ceiling.
  The service believes a ceiling because the grant lets a listener state no other, and holds each decision about a project to it (`rolelease.Caller.Sees`): a caller's scope such as `public` names no project, so a comparison of the two scopes alone would open every public project to an edge listener.
  A refusal for the ceiling writes nothing, not even the outcome of a send, because that outcome would also answer the session's own send under the same id.
  The listener itself holds no role, and a caller whom nobody verified never counts as the same person as another.

- What the listener or the role service passed on, the other one never passes back.
  For a moment each can believe that the other serves a role, and a call would go to and fro; so the second one answers that it cannot say, and the caller asks again.
  An unanswered question who holds a role is unavailable too, because a daemon and Dispatch take the word that nobody holds it for a role that nobody has claimed.

- A role has one serving side at each moment, the listeners or the role service, and only the record of its group says which.
  In the listener one part alone reads those records (`roleSides`, `cmd/listener/role_sides.go`), and each act on a role asks it at the moment when it acts.
  The registry of claims asks it before each read and each write of a claim (`store.Registry.GuardRoles`), so no route and no loop can forget it; a forward and a keep before each try, and each step of a sweep, ask it themselves, since they touch no claim.
  The listener reads the records on a timer and not by a watch: no event says that nothing has changed, and a listener that is cut off would go on serving.
  An answer serves for ten seconds, counted from the moment its read was sent, because a server that was cut off can give an old value.
  "The hub has no such stores" is the one answer that silence does not end, as long as the listener has read neither record and still looks.
  Only JetStream's meta leader can say it, and a stack that runs no role service must not stop its roles with that leader.
  Silence is a question to which no word of the hub came, whatever ended the wait, or the hub's word that JetStream has no leader (`rolestore.Silent`).
  Everything else is a sign and ends it for both records, also where silence follows it: no responder, a refused right, a store that is there without a leader, the other stores of the service, and a listener without any connection.
  A sign stands for its own record until that record is read again as having no such stores.
  The ten seconds count from the last good answer, so a sign that comes after a longer silence stops every role at once.
  Each store of the two is judged by itself, so silence from one hides no sign from the other.
  A store of a role service that is made or deleted in the very seconds in which the hub falls silent can mislead a listener for that outage: it goes on serving, or it answers "try again" until the hub speaks again.
  An installation that is not finished keeps the ten seconds too.
  A listener that goes by that answer shows no number of a record, so whoever moves a group sees it, and has to wait for it.
  The time between two looks counts from the start of a look, and a listener looks at once when it is connected again, so that no read that fails once stops a role.
  Two reads of one record can be under way at once; then the higher number counts, whichever was asked for later.
  "The hub has no role service" is a positive answer, from the stores themselves, and counts only for a listener that has never read a record; a read that fails or is refused is never that answer.
  So a listener that has read a record answers "try again" for every role once all those stores are gone, and one that starts in that time serves every role, since it cannot know better.
  With two sets of servers those stores are the two of the groups' records alone, because a listener asks only today's servers and the others stand on the new ones.
  As soon as such a listener reads the record of one group, it takes the other one for missing until it has read that too, and it looks at that one at once.
  A listener whose auth service gives it no right to read the records ends at its start, before it takes a webhook, and an outage of the stores ends none.
  A listener whose own `ENVOY_EDGE_PROJECTS` is not that of its entry ends there too, and so does a listener of every project whose machine id is not: the hub gives it none of the role service's answers, and each call that it passed on would stay without one.

- What a listener passes on to the role service goes once, but for a claim that hears a clear refusal while its caller waits, with the rights of its caller, and never comes back to a listener.
  The caller's own rights come from the introspection of its token (`ciphertoken.Caller.Authority`), in the one text that the session and the auth service hold too.
  A caller whose sign-in names no projects is passed on with the scope `public` and no projects, which everybody has whom a listener admits; one whom nobody proved is `unverified`, and never the same person as another.
  The listener states its own rights beside those, and the role service believes them because the grant lets the listener state no others.
  Before it passes a claim or a release on, the listener asks who holds the role: a release needs the holder's epoch, which today's clients do not state, and a condition on the holder is tested there.
  Each claim goes under the holder that the listener has just read, with that holder's epoch.
  Where the answer names nobody, a soft claim and one with a condition go as a soft one, and a hard one goes under an epoch that no holder has, so it gets the role only if nobody holds it.
  So a claim that is long on its way takes the role from nobody who came later.
  Where the caller sees the role's project, and nobody knows now whether the holder runs or whether the caller may see it, the service names nobody and still gives that holder's epoch: a hard claim without a condition goes on with it, and a soft one or one with a condition hears "try again".
  Where the service says "try again" without an epoch, as where nobody can say whether the caller may see the project, it can say nothing of a holder, and no claim goes out: the caller hears that nothing was stored, so its client sends a hard claim again as it is.
  So an agent that comes back in a new process gets its own role at once, also right after a stop of every listener.
  A hard claim takes the role also from a holder whom its caller may not see.
  The answers say nothing of such a holder, and no epoch: the claim under the epoch that no holder has is refused, and the refusal names nobody.
  The listener asks once more then, since somebody of whom nobody knows whether they run can have come in between.
  If that answer gives no epoch either, the claim goes without one, and that one late claim can take the role from a later holder.
  The list of holders decides none of this: it names the former holder for the clean-up after the claim.
  A claim that itself hears "try again" is not sent again, since the service can have stored it.
  A release of several roles asks for every one of them before it changes anything, so one that hears that nothing was changed has left all of them as they were.
  Where another process of a session unsubscribes from everything, the holder's own later unsubscribe from everything does not find its role at the service, and the lease ends with the session's presence.
  A claim that has landed is answered as it stands, also where the role's topic did not reach the session's interest row, as for a role of the listener; until the session claims the role again, an unsubscribe from everything does not find it either.
  An answer can still change between the question and the release, or a store can fail: once a role may be free, the caller hears that the call may have been carried out, and the same call again releases the rest.
  A presence record is written before the claim, since the service takes a holder without one for gone.

- "Try again" is said in the form that the released clients take for "nothing was stored": for a send `503` with an error that opens with `contracts.MessageNotSentPrefix`, for a claim `503` with `role_claim_not_written`.
  They take any other `503` after a send for "it may have been stored".
  An answer of the service that got lost is told as `maybe_stored`, and a message that has ended there as a `410`, because the clients send again after each `5xx`.
  A claim whose answer got lost, or which the service does not settle, hears `bus_unanswered`: only after such an answer do the clients repeat it on the condition that nobody else holds the role.

- For a role that a listener does not serve, it hands no kept message over, frees no claim of its own and sends no wake, and it tells no sender that nobody held the role, which it cannot know.
  A message that lies on its side still ends with its hour, and its sender hears that nobody read this copy.
  A role message on the subject of a session that the service does not name as the holder is given back to the server and never ended.

- A listener whose own projects leave out the role's project hears `not_allowed` from the service, also about a session's own hold.
  It cannot know then whether the session holds the role, and can release nothing.
  So it refuses to delete the session's interests with `403`, and an unsubscribe there that names the role leaves its topic where it is: neither says that the role is free.

- A session gives back each role of a private project that its token does not name, and at an edge listener each role of a project that the token does not list, since such a holder gets no mail.
  For a role that the listener serves, the registration itself does this and is refused where it cannot.
  For a role of the role service the registration only notes the session, and a worker gives the role back afterwards (`roleCleanup`, `cmd/listener/role_cleanup.go`), because an outage of the service must cost no session its heartbeat.
  A listener also notes a session whose registration it answers with `503` but can still renew: where the session's interest row, or an edge listener's list of repositories, cannot be read.
  Such a registration can still renew the session, and without the note the session would keep the role for as long as that lasts.
  It notes none whose rights it cannot know (`session.SessionEntry.WithoutCredential`): that session keeps its private roles until a registration says what it may hold.
  What cannot be given back now, also while the role moves, waits for the session's next registration.
  A session is marked as clean before it is judged, so that a claim which lands meanwhile ends the mark.
  All marks end together, since each session without one costs a list of the held roles, and marks that end one by one would have the service list them without a pause.
  A release that uses its five seconds up is the last one in that round, because a silent service would cost as much for each of the others.

  A session on the native path does not register at a listener.
  Its own client claims its roles again after a sign-in with other rights, and gives a role back once the role service answers `not_allowed`.
  A client that has stopped gives nothing back: another session gets the role by a soft claim once the holder no longer counts as live, and by a hard claim at any time.

- The worker reads the lease and then the session's entry, both at their leaders, just before the release: a process that claims the role in between has a later epoch than the one that is released.
  Where the entry names the project by then, it releases nothing.
  An edge listener also releases nothing where the session has registered at another listener by then, since an ordinary listener can give the session roles of a public project that its token does not list.
  Only an edge listener looks there: each other listener gives back roles of private projects alone, and it also notes a session whose registration it refuses, which leaves the entry with the listener of the last accepted one.
  The worker asks as the session, with no right to a project: the service tells each session of its own hold, and takes its release, whatever projects its sign-in names.
  Such a release can still take the role from a newer registration, because a session that claims again keeps its epoch, and because the service can carry a release out as late as `roleservice.ActLimit` after it was asked.
  The listener does not claim the role back: only the session knows whether it gave the role up meanwhile, and its client asks at each heartbeat who holds its role, and claims a free one.

  A role can be free until its session's next heartbeat, at most about 90 seconds, where a newer registration that names the project lands between the last read and the end of the release.
  Another session that claims the role in that time keeps it, and the first one is told.
  Messages of sessions and of Dispatch are kept for the role.
  A Legion daemon asks for its messages not to be kept, hears that nobody holds the role, and gives the message up.
  A session of the fallback server of `claude-envoy` gets such a role back only when its agent claims it again.

  The worker takes the roles from the joined list below, at most once in ten seconds for all sessions together, and only to know which leases to read.
  It has that list read anew, because a session that an old one clears would not be judged again for minutes.

- For a Dispatch a listener passes nothing on, since it may speak for no Dispatch.
  As nobody, Dispatch would see public projects alone, and a held role of a private project would look free; so it hears "try again" until it asks the role service itself.
  Its list of all sessions stays the listener's own on every side, because Dispatch joins it with the service's holders, and an error there would empty its page of the agents.

- The list of a session's roles is joined from both sides, and never from two different states: the listener reads the records again at their leader after both halves, and begins anew if one has changed.
  One joined answer serves for ten seconds and for every request, because each page costs the service a look at every presence.
  Where the service cannot read a role's lease, it names the role as unreadable.
  Such a role stays with the session that the last joined list has for it, and is left out where that list has nobody: its lease can have a holder, so it is never taken for free.
  The list decides no act.
  A hard claim that takes a role from a holder whom the answers do not name looks up in it who that was (`holderOf`), only so that this session stops following the role.

- A holder whose client knows no role service gets its role's mail through its listener (`internal/holdermail`), and the copy in the role's mailbox stays the message.
  The listener stores each copy on the holder's own subject, with an id made of the session, its epoch and the copy, so a second read stores nothing twice and a session that takes the role again gets the copy again.
  The header `Envoy-Role-Copy` holds the id of the copy, and `Envoy-Role-Copy-Place` the number at which it stood in the mailbox, which a receipt needs once the service shows the copy to the listener no more.
  Such a stored message is no mail of the listener: it asks the service again before it gives the message out, and passes over it without a word where the copy is gone or the session lost the role.
  A session that was passed over because it lacked a project gets the copy once it has the project again: the log drops a second store of one id for 72 hours, so the copy then goes in under an id that names the place of the last one.
  Where nobody can say, the message waits, and it holds no other message of the session back.
  The listener asks for that copy alone where it knows its place, and looks through the whole mailbox only where the copy is not there or its place is not known.
  So the listener writes no dead letter for it, reports no end of it and hands it to no other session: the service tells the sender, and keeps the copy for the next holder.
  The receipt goes to the service after the client's acknowledgement, and is repeated until it is answered, while the message is not.
  After the last delivery that the log allows, the next read of the mailbox repeats it.
  It is repeated also once the session has claimed the role at the service itself: the service takes it then, but shows the listener no page any more.
  The word that mail waits comes to every listener of every project, since the service does not know which one delivers to a session, and it is no authority: it only makes a listener read with the session's own rights.
  A claim through the listener starts the same read, so the mail that waited for a holder does not wait for the word.
  That read starts only once the session's record has the projects of the claim's token, because the listener gives each message out by that record.
  A lost word costs a minute, because the service repeats it for unread mail.
  An edge listener may not hear it, since it names sessions of other projects, and reads each five seconds.
  Its notice that messages to a role may be missing carries the role's mark, so that a connection whose token hides the project does not read the role's name.
  Another listener leaves the mark out, because its relay takes a marked message for one to the role and asks who holds it.
  Only a listener that presents a service credential of its own asks the role service for mail: the auth service adds those calls to its login, and a fixed NATS user holds none of them.

- For 72 hours after a noted loss of the leases, a listener claims a role again at the heartbeat of a session whose registration names it (`claimAfterLoss`), since such a client claims a role once and hears nothing of the loss.
  It goes by the session's own registration and never by its copy of the claims, which can name a holder from before the role's group moved to the service.
  It claims only a role of which the service knows no lease: a lease without a holder says that somebody has held the role since the loss.
  The claim names the epoch of no holder, so it takes the role from nobody who comes between the question and the claim.
  The heartbeat succeeds without the claim too, and the next one tries again, so the listener spends at most a second of it on all of the session's roles together.
  The client never hears the new epoch and goes on stating the one from before the loss.
  So a release that states an epoch from before the noted loss counts for the lease that the same process of the session holds now.
  A process that has claimed the role again itself states the newer epoch, and it ends its open releases before it claims.

- A role's epoch starts at the clock: a new holder gets the epoch above the last one or the time in microseconds, whichever is higher.
  So the first holder after a loss of the leases is above every one before it, and a recovery restores and raises nothing.
  It rests on clocks that agree: an act that uses the time stops where the service's clock and the store's are more than 10 seconds apart.
  Two such clocks can still differ by 20 seconds, so for 30 seconds after the noted loss nobody gets a role that has no lease.
  A replica can go by the groups' records from before the note, so whoever makes a lost store of the service again waits 30 seconds after the note.
  That holds for each store but the two of those records, whose loss needs no note.
  A page of role mail from before the note shows no gap, so a holder that reads on after its last number gets newer mail before the mail that is stored below that number.

- What is in a role's mailbox is unread, also after its holder has read it: only a receipt, a refusal or its age takes a message out, and nothing records how far a reader got.
  So a new holder starts at the oldest message, and a message whose push was lost is still there for the next read.
  A message ends by its age also where a listener serves its role: it stays behind when the group of the role goes back, no holder reads it there, and its sender would never hear of it.
  There the service writes no lease, since the listener keeps the holders of its roles itself.
  While the move of a group is not finished, no message of its roles ends by its age, since a copy can lie on the other side and be read there.
  A pass still finishes each end that was written before, also while nobody serves the group, since such an end stands whichever side serves next.
  While nobody serves, the service writes the gap of such an end into the lease only if it is the side that the group leaves.

- The push that tells a running holder of its mail leaves on the role service's login for calls (`natsgrant.RoleService`).
  The login that writes the stores (`natsgrant.RoleStorage`) has no right on the live subject of a session.

- What a session that calls the role service itself reads of its role's mail goes by the person behind it (`member` in its token).
  A session whose token lacks the word counts as a limited one: a word that is missing opens nothing.
  Behind a listener, a session reads what a full member reads within the listener's projects, since a listener's own rights hold no such word.
  The lease keeps the word beside the holder's projects (`rolelease.Visibility`), since the service also judges a push and a wake, which the holder does not ask for.
  The projects that a message names are judged by `rolelease.MaySee`, and its text, for a page, a receipt and a refusal alike, by `internal/visible`, as the listener judges it.
  A page reads the text on the subject of the role's mailbox and not on the role's topic, because a text on a role's topic may not name a role and one in a mailbox may.
  A message in a mailbox counts as addressed to the role's holder, as one on a role's topic does, so a limited session also reads one that names no project.

- A receipt, a refusal and the age of a message each write their end into the message's outcome before they act, and the first end written there stands.
  An end names the copy that it was decided for, and it is written only while that copy is stored.
  So a sender never hears that a message expired or was refused after its holder confirmed it, and the one that comes second only finishes the end that stands.
  A late receipt of a copy that is gone decides nothing for a copy of the same message that a send stored after its outcome expired.
  The call whose delete removes the copy counts its end, once, and a delete whose answer is lost counts nothing.
  A read hands out no message that its age may end by another clock, 20 seconds before its 72 hours are over, and no message whose end stands.
  It judges the age again as it answers, and a replica whose clock is more than 10 seconds from the store's hands out nothing.
  So a read hands out a message only while no end stands for it, and 20 seconds before its 72 hours are over by the read's clock, before a pass on any clock within 10 seconds of the store's can end it.
  A holder delivers a message before it sends its receipt, so the promise ends at the write of the end: a receipt that comes after the end of the age belongs to a message that was delivered and whose sender hears that it expired.
  A sender that sends a confirmed message again within 72 hours of its end hears its first answer, or that it was stored where that answer was lost.
  A copy that such a send stored after the end goes without a second notice.
  Another text under the id of a message hears that the id is taken (`key_taken`), also once that message has ended, and one from Dispatch hears what became of the first.
  A copy of such a text that was stored after that end reaches no holder.
  Once a mailbox is lost, the id of a message that lay there stays taken for other words: a new mailbox can give a copy the number of a lost one, and a late receipt could then confirm a text that nobody read.

- In the role service, what nobody can know now is unknown, and unknown refuses nothing, grants nothing and ends nothing.
  Only the leader of a stream can say that a record is absent; a record that cannot be read, a lost answer and a server that lags say nothing.
  An answer counts only if it belongs to what was asked, by its subject or by the name of its stream (`bus.RefuseCrossed`).
  A read that gets another answer asks once more and then knows nothing, and a write that gets one does not know whether it landed.
  The answer to a purge names neither, so what it deleted is read again before it counts as gone.
  A leader can also name an older lease than the newest, or none.
  So each process remembers the newest good lease of each role that it has read or written, over all its connections (`rolestore.Seen`), and an older one is unknown.
  A deletion leaves nothing behind, so a lease that is not there any more counts as deleted only if the last one that was seen shows that it may be (`rolelease.Lease.MayBeGone`).
  It remembers the record with the highest number that it has read of each group too, from either store (`roles.GroupMemory`), also in a read that failed before its end, and follows no lower one: a group with two sides would have two holders of a role.
  For the same reason a process that has read both of two different records under one number, at once or one after the other, follows neither until it reads a higher number.
  A new process has nothing to compare, and follows what the leader names.
  One that starts while one of the two stores of the groups' records is silent cannot know of another record under the same number there.
  For two minutes after a claim, a holder that looks silent and was not seen since is unknown too, because a session claims before its first heartbeat has landed.
  The read service writes the presences of the native sessions, so while it is away, and until it has been back for 300 seconds, an old or missing presence of such a session is unknown as well.
  Which side serves a role is such a thing too: a service that cannot read the groups' records hands no send to a listener, and a new process takes no request before it has opened the stores that stand on the servers of `NATS_URLS`.

- Each act of the role service writes its records in an order that a crash can cut anywhere: the link to a replaced session before the lease, the copy of a message before its outcome, and the outcome of an end before its notice, its gap and the delete.
  The next try of the caller, a repeat of the send, the first pass of a process and each pass in the last hour before a copy's 72 hours are over finish what is missing, so a role message can come twice and never ends in silence.
  That rests on a pass in that hour, because the outcome, and with it the end, is kept for 72 hours after it was written.
  A copy that cannot be deleted for 72 hours after its end is told again, under the same notice id, and notes a second gap.

- Each release reads only outcomes with its own fields, and an outcome that another release wrote is unreadable to it.
  A repeat of such a send hears that nobody can say, and the copy cannot end until the outcome is 72 hours old.
  A read passes over that copy, since nobody can say how it ended, and hands out the other messages of the role.
  A read passes over a copy whose outcome the store keeps and cannot read in the same way: three spoiled values, or a block that the stream's leader cannot open.
  So all replicas of the role service run releases with the same fields of the outcome.
  A move to a release that changes them, or back over such a release, takes that stall for each message whose outcome is still kept.

- The holder of a role reads the same text of an event as a session gets from a listener, by the rules of `internal/frameprojects`.
  While no project is private, both give the whole text, without the fields that a listener adds.
  While nobody can say which projects are private, an event whose text depends on that waits in the mailbox for a later read, and is never cut for good.

- Whoever may ask the server something can have its answer stored under a key of the role stores, over the record that stood there.
  So the leases, the links and the groups keep three values of a key, and nobody judges by a spoiled one: a read of a lease or a link at the leader first writes the last good value again, and a read of a group's record takes the last good one and leaves the writing to the minute pass, so that three spoiled values between two passes lose that record in its store; each stream of role mail refuses a second message on a subject.
  Such an answer can copy a whole record that somebody wrote elsewhere, with headers of the hub that nats.go does not always show, or with no header at all.
  So a stored message is judged by its raw header (`bus.WrittenByClient`): a put counts only if it names the revision that it replaces, and a message in a mailbox only if a client surely wrote it.
  A header can also have the server delete other values before anybody judges it, so these stores allow no roll-up and no life of a single message.
  A key is deleted by a purge at the leader then, which leaves no marker and tells no watch.
  The list of held leases comes from a watch, which cannot tell a copied record from the record, so a process reads each new value of it once at the leader.
  A watch says nothing of what its server cannot read either, so the leader's own list of the leases says which ones are missing, and a role whose lease the leader does not return is named as one that nobody can read.
  The text of a lease or a link counts as ours by its version alone, of whatever release, so that an older release does not undo a newer one's record.
  A group's record is spoiled if this release cannot read it (`roles.DecodeGroup`), so that none without a number hides the good one under it.
  One that a later release wrote is not spoiled: it stops the group, whatever lies under it.
  What lies in a stream of role mail under no copy's subject, or under one of a role whose mail lies in another stream, would never end, so a pass deletes it, but for the barrier of an operator's hold and the cutoffs of a group that moves.
  One that has the header of a copy stays, and the log and a gauge count it: a release that places copies otherwise can have stored it.

- The record that says which side serves a group lies in two buckets, since without it no role of the group is served.
  Each record has a number, which alone says which of two is the newer one, and every reader goes by one function, `roles.JoinGroup`: with two answers to that question the listener and the service could both serve a role.
  A program that writes no record, such as a listener, reads them with `rolestore.GroupReader`.
  Where both hold the records, the loss of one stops nothing, and the next minute pass copies the record there again.
  The pass only copies, byte for byte, and never makes a record of what one process remembers: every process would follow that one, and a stale one could take the group back to a side that it has left.
  So it copies from one bucket into the other only what both gave in that read, since a silent bucket can hold a later record, and puts a bucket's own last good record back over a spoiled value without the other one.
  Where nobody can know which record counts, nobody serves the group and each call hears that it can try again, and only a person writes the record again.
  Outside a move, `rolestore.CreateGroup`, `ChangeGroup` and `ReplaceGroup` alone make a record, and the time in seconds is the lowest number that they give: after a loss of both buckets nobody can read the last number, and every process that has seen it must still follow the new record.
  An operator calls `ChangeGroup` with `envoy-role-service change-group`, which waits after the note of a loss, so that a store made after the command is made late enough.
  It gives no group another side and moves no role between the two groups: only a move carries the unread mail and holds back a late write of the former side.
  It takes another list for the small group only while both groups are on one side and no move is unfinished.
  If the places of the two groups differ, it also waits until the later one is 72 hours old: a role that changes groups gets the place of its new group, which could cover a message that nobody read, and after 72 hours the log holds no such message.
  A record that a move wrote also names the goal of the move, how far the mover has read the side that the group leaves, and the place.
  Only such a record has version 2; every other one keeps version 1 byte for byte, so nothing changes for a reader until the first move starts.
  A release that knows version 1 alone takes version 2 for a later release's record and serves nobody by it, so each program on a stack has to read version 2 before the first group moves.
  The place says up to where a move has carried over the role messages in the listeners' log, and names up to 500 single copies behind it whose message was read meanwhile.
  It stays after the move, since the log still holds those messages.
  The list of the small group takes 30 KiB at most, since the store takes 64 KiB and a longer list would leave no room for 500 such copies at the step that opens the new side.

- The role service asks the functions of `rolelease` (`group.go` and `move.go`) what to do while a group of roles can move, and the listener asks none of them.
  They take the side that asks as an argument, because with two rules both sides could serve a role, or both could leave a message to the other.
  The service hands in what it has read: the record of the group and the last cutoff of the group in the store of the act.
  `NoteOf` alone says which side a record names, and whether the group is stopped or its move unfinished: the service asks it, and so does `roles.Group.Note`, which adds the place.
  `MayGoOn` says whether the service may go on with an act, `Look` whether a claim, a renewal or a release counts once it is written, and `MayEndForAge` whether a message may end for its age.
  What nobody can tell is an answer of its own and the zero value: a caller hears "try again" then, and an act without a caller holds still.
  A copy in a mailbox that a mover wrote names the number of its move in `rolelease.CopyRecord`, and the service ends it for its age only while the service serves the group.

- The listener ends a kept message of a role with two writes: the mark of the end on the record of its lane, and then the notice to the sender or to Dispatch (`cmd/listener/role_ends.go`).
  Nothing takes the mark back, because a mover that finds it before its own cutoff leaves the message where it is and sends the notice itself.
  The mark has a condition of its own and a write carries only one, so the notice carries the one on the last cutoff that the listener read before the mark.
  Behind a newer cutoff the log refuses the notice: the message moves like each other one, and its sender must not hear that it has ended.
  A later walk sends a notice that is missing under the same id.
  It waits with that in a stop, and it sends none for a message that is done by the place.

- A pass over the own subject of a role's former holder hands the messages that it did not read to the next one (`takenMail` in `cmd/listener/role_takeover.go`), and two rules of a move hold there too.
  It leaves out a message that is done by the place, and none because of the side that serves: what the listener last read of that can be ten seconds old.
  So where the role service serves and the place does not have the message, the pass stops there and goes on later.
  It leaves out a message for its age only once it has read the cutoff and the group is in no move.
  Where nobody knows how far the former holder had read, the age counts in a move too: the next holder would otherwise get up to 72 hours of messages that were read long ago.

- The stores of the role service can stand on two sets of NATS servers that have no link, and `topology.ServersOf` says on which set a store stands.
  `rolestore.OpenLog` and `rolestore.OpenNative` each open the stores of one set, and a test compares them with that table.
  The leases, the links, the outcomes and the role mail stand on the servers of `NATIVE_NATS_URLS`, where the agents read them.
  The servers of `NATS_URLS` hold the log, the presences, the list of private projects and both stores of the groups' records.
  No act needs one write on both sets: each act writes its records one after the other, and each of these writes can already fail alone, so a crash between the sets leaves what a repeat or the minute pass finishes.
  Both stores of the groups' records stay on one set, because with one on each a crash could bring an older record back on one of them, and two sides would then serve one role.
  Without the servers of `NATS_URLS` the service serves nobody, since nothing else says which side serves a role.
  Without those of `NATIVE_NATS_URLS` it passes on what a listener serves, looks after the groups' records and answers `unavailable` to the rest, so an outage there stops no role that a listener serves.
  Where `NATIVE_NATS_URLS` is empty, all stores stand on one set.
  Nothing copies a store from one set to the other, so a stack gets its second set before the service serves a group.

- A replica that stood still can write long after the group of a role has moved, and no wait proves that it has stopped, so the role service holds each act to the cutoff that the mover wrote into the store (`internal/roleservice/sight.go`).
  A message carries the condition that the last cutoff of its group in its stream is still the one that the service read, and the stream refuses it otherwise (`rolemailbox.ErrCutOff`).
  The server lets one conditioned write at a time rest on a cutoff and refuses each other one at once, so the store writes again after a random pause of 1 to 5 milliseconds.
  A lease has to carry the condition on its own revision, so no store can refuse a late one: after each claim and release the service looks at the lease, the cutoff and the leader's record of the group, in that order, before it answers (`rolelease.Look`).
  Where no cutoff stands, an answer that writes nothing needs the leader's record too, read after all that the answer rests on.
  The acts that wait for that record at one moment share one read, and none takes an answer whose read began before it asked.

- The outcome of a send keeps what the notice of its end needs (`rolelease.Sent`), since a copy can lie where nobody can read it when its end is decided.
  Each try of a send makes new ids for that notice, so a repeat that finds the copy in the mailbox records those of the copy.

- Role mail lies in four streams, and all mail of one role in one of them, by a number that `topology.RoleMailStreamOf` makes from the project and the role.
  Each stands and fails alone: while one has no leader, its own roles hear `unavailable`, and a pass does the work of the others and is not whole.
  The number stays inside `internal/rolemailbox/jsstore`: a mailbox, a copy's id and what a client sees do not have it.
  Each stream says in its metadata which one it is and of how many, and the service serves no role from a stream with another count, since mail that waits would not be found.

- A minute pass lists all waiting mail and reads only the copies that it does not know yet and those that are 72 hours old, since a copy never changes.
  The clean-up of the leases and the links reads all of them, so it runs once an hour for each process (`roleservice.Signals`) and not once for each new engine.

- The role service serves no role on a connection that the hub never ends, or ends later than `natsgrant.MailLoginLife`.
  When a project turns private, an answer that was judged before can still wait in a replica that stands still, so everybody else waits until the last older login of each service that hands out mail has ended.

- The stores of the role service ask a stream's leader again where nobody answers, and send a write once.
  A read of the leases, the groups, the presences or the private projects (`internal/rolestore`) asks three times in five seconds.
  A read of the mailbox (`internal/rolemailbox/jsstore`) asks five times, one second each.
  Its list of all mail begins with such a read of each stream, and then asks once for the list, with five seconds for the answer.
  A leader that is lost never answers what it was asked, and a write whose answer is lost may have landed; deletes can make a stream stand still for two seconds, so a shorter wait would fail calls for nothing.
  A server that does not lead the stream can answer too, and a read then asks again for a second (`bus.LeaderAsks`).
  That JetStream itself has no leader, a server says only half a second after it was asked.
  Each try of `internal/rolestore` has room for both, and the mailbox counts that second outside its tries, so such a read ends within about a second and a half with that server's answer, and does not wait as if nobody had answered.

- An engine has its stores on one NATS connection to each set of servers, and every answer and every push leaves on another one.
  None of these connections connects again by itself.
  A bucket that was deleted and made again starts its revisions anew, so a write decided on the old one could land in the new one; and an answer that was judged before a project turned private may not go out on a later connection.
  So a new connection gets a new engine, which reads everything again, and it takes the requests before the hub ends the old one.
  After the loss of a connection to the servers of `NATIVE_NATS_URLS` alone, an engine on the stores of `NATS_URLS` serves until the others answer again.

- A hand-over of Dispatch does not overtake an older message that is kept for the same role without a keep time of its own.
  A Legion daemon that says that it answers for its stopped agents, which none does today (`legionProjectAnswers`), takes a comment or a message for one at once, so on its stack that one can come before an older event.
  The listener asks the kept lane itself before each forward, because the end of a drain does not say that nothing waits: a drain also ends where the holder has gone, and waits where another listener walks the lane.
  Where NATS lists a message of the lane, or its cursor, and cannot read it, the hand-over goes on all the same, where every other caller treats the read as unfinished.
  So it does for another role's kept message that lies before the lane's next one, because the search for that one reads the kept messages of all roles in turn.
  A drain needs the same reads and goes past what NATS cannot read only once a walk has noted it, so until then nothing kept on that lane can reach the holder, and a wait would stop Dispatch's messages to its role, and to each role whose next kept message lies behind it.
  A drain that meets such a lane reads it again later with the role's lock free, so one damaged message holds up no other lane of the role.

- A lease keeps a singleton loop to one holder but does not stop a late write of a holder that lost it.
  Some of Dispatch's loops check for such a write, because it does harm there: the merge window, delivery, CI and reference excerpt reconciles, the check states settler, and the Legion state and delivery event intakes.
  A holder of one of their leases or holds advances its generation (`duty_lease_generations`) before its first write, and each write of these loops that would do harm late goes through the fenced calls of `internal/dispatch/duty`, which check the generation in the write's own transaction.
  A late delete in NATS can remove an intake's durable, so the intake's hold records the position from which the next holder creates it again.
  A NATS server that sees no leader answers from its own copy, so an end of the stream before a message that an intake was handed moves no position until a stored message shows that the stream lost messages.
  That rule has two exceptions: on a stream of one copy the first such answer decides, and the intakes of the two dedicated CI streams refuse an answer that names no leader and take any other at once.
  A write made through the pool alone lands after the lease is lost, and nothing reports it.
  The check compares generations, never how fresh the fact is, since a guard on freshness needs its own rule for each kind of write and misses some of them.
  A generation orders the holders of one lease alone, so a write that a second loop or a request also makes, such as a workflow run's reading or the end of a sign-in, carries a condition of its own.
  The merge bot's landing is fenced under the merge window's lease, but no fence reaches GitHub.
  So the landing checks its fence right before each `merge-bot` success it posts and each failure a sweep posts, and a later landing takes back a success that a former holder still delivers within two minutes of its intent.
  The sweep at the next start of a process takes back one that comes later.
  What GitHub did with a merge is recorded without a fence, since the former holder that made the call may be the only process that knows it.
  A merge on another commit than the one the bot read is recorded in one transaction with the stop of its landing, so no holder reads the merge without the stop.
  The keyword fill checks its hold's row in the transaction of each batch, and the outbox in the statement that records a publish.
  Other leased writes can run without such a check.
  Write there only what does no harm when it lands late: a claim, a compare-and-set, or a value that the next pass reads again.
  The search items worker takes its lease for one transaction (`duty.TryTransactionLease`), so none of its writes lands late.

- The parts of a GitHub event fail each on its own.
  A head that is not stored does not stop the write of its merge's timeline row.
  Only a whole list of ended jobs uses up a delivery's one write of a deploy run's jobs, so that the same delivery can write the rest.

- Dispatch parks an event that the merge window cannot apply only after the delivery's other work has its final answer.
  A handback required by that other work is decided before any park is attempted.
  Parking uses a bounded context with the delivery's identity and lease fence, since the intake context can end before settlement.
  A park that fails hands the message back at any delivery count, a refused lease fence included, because the event would otherwise be lost to a failure that passes.
  Only a park whose values PostgreSQL refuses (SQLSTATE class 22 or 23) ends the message, with an ERROR line.
  An event already recorded as applied ends as `ack`; a malformed event or one finally parked ends as `give_up`, even when both acknowledge the message to NATS.
  If a committed park's answer is lost, a later delivery can end as `ack` while the repair debt remains.

- Whoever adds a text that the merge window or the merge bot stores about a pull request says which other pull requests it names, or that this is not known.
  A text that copies words which others chose, such as the name of a check, a job or a branch, is one whose names are not known.
  A reader takes a text whose names nothing says for one whose names are not known, and never for one that names none.

- The daemon's intake, the listener and Dispatch's readers of events take only the messages that their own consumer delivered, and answer no other (`natsconn.OwnDeliveries`).
  A server that serves a pull across accounts can, very rarely, hand a reader another consumer's message, and an acknowledgement would take that message from its right reader.
  A reader that acknowledges nothing does not go by that check: nats.go's watchers of a key-value bucket and the daemon's scoped read (`packages/daemon/internal/intake/scoped_read.go`), which fails that one read on a message of another consumer.
  A stored message is data, whatever headers it has: none ends a reader that goes by the check, or makes it publish.
  A reader that pulls takes its messages from its inbox as they come (`bus.PullOwn`, `bus.SessionPull`), and the daemon's readers end their reading after a message with a `Nats-Pin-Id` header and go on with a new handle of their consumer, because nats.go's `Consume` ends after such a message.
  The listener's durable and Dispatch's push intakes read from a delivery address of their own, each on a plain subscription (`bus.Client.OwnMessages`, `bus.Client.Subscribe`).
  Such a reader answers the server's flow control itself, on a `$JS.FC.` subject that names its own stream and consumer alone, and never for a message that carries an acknowledgement address.

- The auth service ends each login it admits after at most 15 minutes, so that a withdrawn right does not outlive it, and a connection it ends publishes and receives nothing until it is back.
  A service that signs in with a platform token starts to log in again before then (`natscred.Service`'s keeper): at the latest 2 minutes before the shortest login a hub that draws login lengths can give ends (`natscred.ShortestCalloutLife`).
  The keeper draws that moment for each login, so two copies whose tokens end together do not stay in step and lose their connections together.
  The keeper first tries the token it reads on a throwaway connection and reconnects only once the auth service admits it, so that a token the auth service refuses does not take down a connection whose login still works; the reconnect reads the token again.
  It does not try a token that expires before the token it presented, and in the last 10 minutes of that token it tries only a later one, since each login on a token with 10 minutes or less left would end sooner than the one before.
  Each connection counts the keeper's renewals (`natscred.Renewals`), and the listener makes once more, on the new connection and within the call's own budget, a call that such a renewal cut (`bus.OnceMoreAfterRenewal`): a registration's read and clear of its known-session record, a role's renewal and the scan of the merge records.
  A session consumer call that finds the cutover marker's gate shut by such a renewal reads the marker once before it is refused, but only on a connection that is up: the session-consumer connection answers a loss at once (and so does a call under a lock, `bus.WithLockHeld`), so a call made while the renewal's reconnect is still down is refused at once, as before.
  A call cut any other way is not made again.
  A connection of Dispatch, the listener, the broker on the connection of its wake lane or the daemon that the hub ends anyway, or that loses its link, redials as `natsconn.PromptReconnect` says: at once, and then after waits that grow to 2 seconds.
  The listener's first waits stop at half a second, because its delivery lease would otherwise end during a short loss of the link.
  `bus.WithConnectInBackground` sets that rule, and so do the listener on each of its connections, Dispatch's `ci-backfill`, and the daemon where it signs in with its service token.
  A connection with that rule stays open however often a server refuses it (`nats.IgnoreAuthErrorAbort`), because not everything opened on it moves to a new one: the listener's store of used broker tokens would refuse every token until a restart.
  The daemon's login by seed keeps nats.go's own wait, because nats.go closes such a connection for good once a server refuses it twice in a row for the same reason.
  Each service login draws its own length evenly between 70 and 100 percent of the smaller of its maximum, which is `natsgrant.MailLoginLife` for a login that hands out mail, and the rest of its token, so two copies that sign in together need not end together.
  With less than two minutes left it gets all that is left, without a draw; `operator` and `topology`, sessions and ClickHouse get no draw.
  Every wait for an old grant to end counts from the maximum, never a draw.

- One auth service answers two sets of hub servers, today's and those with the layout `native`, each on a connection of its own (`cmd/cipherd/nats_sets.go`).
  Only today's servers decide whether a copy is ready, because the same copy gives out every secret, and a fault of the new servers must not hold up its release.
  While both lists are set, each set answers only servers of its own layout, because an address can lead to a server of the other set by a second name, and the rules for the new servers read no stop of today's.
  With one list, the tag of each server chooses the rules for it, so the new servers can be the only ones.

- A NATS subject Envoy sends has one exported name in its owning package, and `natsgrant` builds every grant from those names, so a client and its grant agree.
  The Legion daemon and the auth service each compile the table of the daemon's consumers (`natsgrant.DaemonConsumers`) and deploy apart, so a release of the auth service with a new row comes before the daemon that opens it.
  A release that drops a row comes after the last daemon that opens it, because a daemon that is refused the create of one of its consumers does not start.
  The login of a `daemon/-/-` entry reads the info of its own consumers and never the notification stream's, because the stream's info counts the messages of every project's subjects.
  That login publishes the state and worker lanes of its own projects alone.
  The login of a `daemon/-/-` entry reads no GitHub notification but those of the repository cache: a subject of GitHub's lane names a repository and no project, so no row can hold that lane to the login's own projects.

- Dispatch, the listeners and the auth service deploy apart, so each release carries the rights that its auth service gives, `dispatch-grant.json` and `listener-grant.json`, and a deployment can compare the files of two releases before it moves one of these programs.
  `cmd/dispatch-grant` writes both files, and its package comment says for which stand-in machine ids and project.
  `natsgrant.ListenerEntry` alone composes the grant of Dispatch's entry and of each entry that a listener signs in under, for the auth service's answer and for these files, so the two differ only by the denies that the service adds as it issues the grant.

- Dispatch and the listener beside it sign in for one machine id under an entry of its own kind each, `dispatch` and `dispatch-listener`, so that a fault in one cannot use the rights of the other.
  With a listener's rights, Dispatch could take a role from an agent at work; with Dispatch's, the listener could speak as Dispatch, open a private project or write Dispatch's events.
  The grant of `dispatch-listener` starts from what this listener uses (`natsgrant.DispatchListener`), because a right that is there from the start costs a login level to take back, and one that is missing costs none to add.
  It holds none of the role service's calls on the mail of a session's role (`natsgrant.RoleDispatchListener`), since no session registers at it and the service believes the session that a listener names.
  Of Dispatch's lane it may publish only the copies that Dispatch's sends ask this listener to store, each for one session, and Dispatch's events stay Dispatch's alone.
  It reads the presence records, since Dispatch asks it before a send whether a recipient on the native path runs, and it writes none.
  A deny beats an allow in NATS, so the grant denies each other family of that lane by name, and takes the names from `contracts.SubjectProjectFamilies`.
  A family that the table lacks is refused too, but for its subjects with as many tokens as those copies have.
  A listener beside Dispatch that still has a `dispatch` entry runs with Dispatch's grant.

- `natsgrant.NativeSession` holds all the rights at the hub of a session on `native` whose program can run that path, and the auth service gives such a session these rights alone.
  At the read service it publishes the session's heartbeat and the calls `list`, `mail`, `receipt`, `refuse` and `read`, each for the session's own id and context alone, so a further call of that service needs its own change of this grant.
  A program that is too old for its session's path may only subscribe there, to the session's deliver subject and Dispatch's control subject, and publishes nothing.
  `natsgrant.NativeSession` does not build on `natsgrant.Session`, which holds the deliver subject of `legacy`, since a session takes its mail by one path alone.
  Both take the rights for Dispatch's live view and the ACP relay from one helper, `viewers`, so a right added there reaches both paths, and one added to `natsgrant.Session` alone reaches no session on `native`.

- A program that follows topics has the name that `program.Name` makes from the account and the issuer of its token, and the rights of `program.Rights`, which are the same for every program but for that name.
  So its sign-in and the program itself work out both from one token, and no setting, store or question holds them.
  The name stands where a session has its id, and the read service and fan-out treat it as one.
  So no session signs in whose id begins as a program's name does: it could read and confirm that program's mail.
  An account that several programs or Google's own services can run as gets no name, since they would share one list of topics.

- `natsgrant.Program` is what `natsgrant.NativeSession` holds for the read service, from one helper, and no more: a program sends no message, reaches no role and calls no store.
  The auth service gives it at the new servers alone, and only where its settings let programs in (`natscallout.Settings.Programs`), which `cipherd` never does.
  Those settings name the Google Cloud projects whose accounts may sign in, since Google signs a token for an account of anybody's project, and the accounts that agents' pods run as or get a token of Google for, which may not.
  The service does not start with programs let in and no list of those accounts, or an entry in it that it cannot read, since each agent of such a pod could sign in as one program.
  Nor does it start so where it cannot read which pods and accounts have ended, or has no key for the labels by which the operator finds a connection to end.
  The call `read` brings the full text of a message that came for the program, and also stored messages of a topic that it does not follow, since NATS sees one subject for both; the read service judges each message by the stated rights.

- A stack's program records are one JSON file that says what each program may follow and publish and which topics it may read with a consumer of its own, and what Dispatch's login holds (`natsgrant.ParseProgramRecords`).
  No login and no read service takes the file yet, so each still gives its rights from the code.
  One function judges the file for the deployment's test and the auth service, and refuses it whole with each record, entry and reason, so that a file that passes the test of a release stops no auth service of that release.
  A record never changes `program.Rights`, because the login and the program itself build the subjects of its calls from that value, and a program that is already built would ask on others than its login allows.
  nats-server checks a login's denies for a message that is sent live, never for a stored one that a consumer delivers.
  So a program's own consumer has one topic without `*`, in a root of the log that holds no mail and no project's events, and its create names the topic in the subject, where the server holds the request's filter to it.
  `streamRootReach` (`internal/bus/stream.go`) marks each root as open to such a consumer or as protected, and `internal/bus/program_roots_test.go` fails for a root without a mark, so whoever adds a root decides it in the same change.
  Dispatch's record has the form of `dispatch-grant.json` and its machine id, and `ProgramRecords.Dispatch` puts the stack's own id in its place.
  The record can take a right away, but no deny of the code, and it can name no right that the code of the release that reads it lacks, but for a program's topics and consumers named `dispatch-`.
  A deny that the record adds keeps its words on every stack, so the validator refuses one that would leave a part of an entry with the machine id on another stack, and names the entry to leave out instead.
  So a right leaves the record before the release of the auth service that drops it from the code.
  `envoy-broker program-records check` runs that function on a file.
  With the `dispatch-grant.json` of an earlier release it also exits 1 for each right that its own release gives Dispatch, and neither the earlier one nor Dispatch's record does.
  It writes only these to standard output, each as a JSON object on a line of its own, for a program that adds them.
  It names no right that both releases give, since somebody took that one out of the record on purpose, and where a new right takes such a one in, it says which part to deny.

- Every grant built from `natsgrant` that the auth service issues or a hub renders denies each protected consumer call its allow reaches unless the owner list keeps that call.
  The inventory is built from the stack's project list and listener machine ids; the auth service starts only with both lists, and a hub requires them beside a static user that it builds from `natsgrant` with a grant that names protected consumers by wildcard.
  Inventory ids name distinct listener durables, so two spellings of one durable cannot give it two owners.
  The shared listener-id rule refuses a reserved durable on the broker, hub and listener-start paths, even without an inventory.
  A name of a daemon's consumer stays in the inventory after its row is gone (`consumernames.DaemonDurables`), because a reader that an earlier daemon left can still stand.

- A subject family that only named writers publish (`natsgrant.ProtectedFamilies`) is denied where a grant leaves Envoy, by the auth service's answer and the hub's render, to `Host`, `Dispatch` and the four shared-listener grants, unless the grant is one of the family's writers or allows no subject of the family, and whatever its builder holds.
  An edge listener, the listener beside Dispatch under an entry of its own (`DispatchListener`), the tools that move a session (`SessionMove`) and a role group (`RoleMove`), and the storage logins of the role service and the read service (`RoleStorage`, `CatchupStore`) take these denies from the auth service's answer alone: a hub's static edge user brings its own rules, which have to hold them.
  Some of these denies are in a builder too: `Host` denies `notifications.legion.*.wake`, `bus.PrivateLegionWakeSubjects` and the unused `private.*.notifications.legion.*.wake`, which login level 1 denies, `listenerGrant` the barriers of the notification stream and of the session mailboxes' stream, and `RoleStorage` that of the role mailboxes' stream.
  `Host`, `ListenerHost` and `WebhookListenerHost`, whose plain `notifications.>` subscribe would hear it, also refuse the subscribe of a session's list (`notifications.envoy.list.>`), the one family whose content a reader may not see.
  A listener reads one session's last list entry at the log's leader, by the stored-message get that it has for every message of the log, to learn which session replaced it.
  `natsgrant.ProtectedFamilies` states each family and its writers, and `natsgrant.Builders` each grant with these denies, so a deployment's check reads the same rows that make the denies.
  `staticcensus` judges the static users of a rendered `auth.conf` by those rows, those of the `authorization` block and of each account.
  In each block it reads, it refuses a key or a form that `infra/core` does not write, since nats-server reads more forms than the census does and one passed over could hide a publisher.
  A key the render gains there is added to the census too.
  `natsgrant.DeniedFamilies` computes from the two which families every grant but a writer's refuses, for a check outside this repository.
  An entry of `natsgrant.Builders` lacks the protected-consumer denies, which come from a deployment's own lists.

- With `BROKER_NATS_STREAMS_OPERATOR_MADE` true on every replica of the auth service and `streamsOperatorMade` true on the clustered hub, only the topology Job, and the operator while the writer hold is held, can create or update a stream, since either call carries a configuration that can read every stream of the account.
  The first takes a stream's create, update, delete and restore out of the auth service's other answers, the second out of every static user but the auth service's own, since a static user never asks the auth service, both through `natsgrant.ForCallout`.
  The auth service's own user renders as given, so with `streamsOperatorMade` true the hub refuses that user any grant but the auth service's: subscribe `$SYS.REQ.USER.AUTH`, and publish under `$SYS._INBOX.`.
  The Job's grant names the streams of its table and the update of `ENVOY_NOTIFICATIONS`, and holds no restore, and no delete but that of `topology.LeftoverStream`.
  The two audit drills keep the delete of `audit/drill`, a stream that cannot exist.

- A clustered hub with a login level takes a sign-in answer only from an auth service that offers this level, because nats-server lets the login user subscribe with that level's queue alone.
  With `loginJudge` it also lets that user subscribe with the judge's queue, where a second program hears each sign-in; nothing but that program's own code keeps it from answering.
  A level changes only when a server starts, never by a reload: a reload that takes a queue away does not tell the other servers, and two of them can then pass a sign-in request back and forth without end.
  So the level also stands in the hub's `auth_callout` block, a change of which nats-server refuses to reload.

- The auth service asks a hub for the queue of each level that it offers, right after each connection and in one round trip, because a sign-in fails that no auth service takes in time.
  It asks for a queue that no level uses too: only a hub without a level accepts that one, and there the service answers at level 0.
  A hub without a level that has `loginJudge` refuses it, and there too the service answers at level 0, in the queue `envoy-auth`.
  Such a hub gives a sign-in request to each queue that stands, so the service leaves every other queue before it says that it is ready.
  Silence is no refusal, so a hub that is down stops no rollout for longer than 10 seconds.

- A proof of a hub's accounts stands only where the last comparison of every server with the hub's file passed.
  A server can lag behind the file, and nats-server drops an error that it meets while it takes accounts in at a reload, so neither the file nor a server's word for it is enough.
  `natsproof` removes the proof before it reads anything, because an old file can come back after one that a server never took, and its hash with it.
  A deploy removes it before it changes what a server starts with.
  The same write puts a random value of the run beside the proof: Kubernetes keeps an object's version where a write changes nothing, and an older run could else write its proof after a newer one had failed.
  Equal answers prove equal accounts only for a file that nats-server reads in one way and shows whole.
  So `natsproof` takes only the forms that the hub component renders, and mappings, and refuses every other file by the name of what it does not take.
  A form that the component starts to write joins that list in the same change: a test holds every golden file with accounts against it.
  No answer of a server shows an export's `response_threshold`, the `leafnodes` block, who may sign in, or what the server kept of an earlier file at a reload, so for these only the server's `envoy-file` speaks.

- A level's record on `main` never changes, because a hub that runs the level relies on what the record says.
  A test compares each record with the pull request's base (`natslevel/records_base_test.go`).
  A new deny or a new exemption is a new level, and an auth service offers a level only while its code still holds each deny of that level's record.

- The listener derives key-based message identities and delivery-record keys through `bus.MsgIDKey`.
  For a publisher-owned key and for the daemon's `legion-` family, the base is the dedupe key itself, followed by a content digest for a daemon outbox key; for every other key it is `envoy.caller.` followed by the key, a prefix no publisher writes.
  A program chooses its keys itself, so the base of a message under source `program` also holds its topic (`envoy.program.<topic> <key>`), and in the listener the program's message never counts as a repeat of a publisher's, a daemon's, a caller's or another program's.
  The listener refuses a message stored on a program's topic that names another topic or a role, as on every team subject (`copyrules.ReadStoredFrame`).
  A subject-only durable acknowledgment does not inspect its envelope or count a refusal.
  The host takes no program's key as the name of its event: it knows a repeat of a program's message by its event id alone.
  `ENVOY_LEGION_KEY_POLICY` stages who may publish under that family: one decision allows only the daemon's own broker token, `observe` (the default) records it on the request record line and changes no outcome, and `enforce` refuses every other caller with a retryable `403`.
  That refusal is a plain `APIError` naming `dedupe_key`, neither a capability refusal nor a publish-denied text, because the daemon's outbox finishes a row on those two and retries it under the same key on any other refusal.
  Enforcement follows evidence from real traffic that every deployed daemon's credential is allowed, because a refused notice waits in the daemon's outbox until the listener accepts it.
  A takeover copy and its withdrawal mark instead share a logical identity containing the original frame's stream sequence; compatible readers retain those coordinates separately from the storage id.
  Caller-supplied envelope keys do not change; the listener's takeover copy of a Dispatch `publish.` message uses `publish.takeover.<hex>` so a caller's earlier minted key cannot suppress it at the host.

- A message's logical identity and its storage id are two values.
  The logical identity (`bus.ForwardMsgID`, `bus.KeptMsgID`, `bus.KeptAttemptMsgID`) is a protocol value: envelope ids and keys, mention keys, receipts, the role service's `publication_id` and the listener's records stay clear.
  The storage id is the `Nats-Msg-Id` header alone, and `internal/bus` gives it a distinct Go type and makes it where it builds the header.
  With `ENVOY_MESSAGE_ID_KEY_FILE` set, Go's established HMAC-SHA256 implementation takes JSON `[kind,logical]` under the deployment's shared key; the actual subject is no additional input.
  A Legion hand-off is stored under the kind of the message it carries (`bus.Client.PublishRetained`), and the lookup of a stored copy asks under that kind (`bus.Client.StoredUnderID`), so a keyed send keeps one destination with the key as without it.
  The physical id has a fixed version prefix and lowercase digest, with no clear suffix.
  Without the key, the storage id is the existing clear logical id.
  The stream drops a second message under one id on any subject, so a session that could work out an id could make another program's message vanish.
  Nothing appends to a keyed storage id or extracts logical coordinates from it.
  A keyed kept copy carries compact versioned ASCII metadata on the listener-owned role kept lanes; the lane supplies its role, its validated envelope supplies an ordinary keep's key, and a takeover copy or withdrawal mark retains the original key in unpadded base64url.
  Writers supply the attempt, original frame sequence and after-mark lineage explicitly.
  One builder makes the logical id from those coordinates, and a keyed kept publication without valid coordinates is refused before storage.
  Metadata is validated against the trusted lane and envelope, and caller-supplied headers on ordinary lanes confer no authority.
  Explicit original keys may be empty, and role validation uses the retained-frame reader's canonical claim interpretation.
  Malformed or contradictory keyed metadata never turns a withdrawal mark into mail or a wake.
  Clear copies keep their existing headers and legacy identity parser, except that a withdrawal mark carries no receipt headers.
  `StoredMessage.MsgID` remains the stored header, and readers get validated logical metadata separately.
  A compatible reader without the key still recognizes a keyed withdrawal mark and direct-send record.
  Sessions and programs that run beside them hold no key; independent random lane ids, independently keyed CI writers and nonce-backed publication protocols keep their own storage ids.
  On the broker's wake lane and the notice lane, `internal/bus` stores an id that `native.LaneMessageIDAllowed` accepts as it is, because their readers apply no other.
  The listener stores its own notice through `PublishOwnNotice`, which keeps the notice's random id on a session's agent subject too, so a repeat of a recorded notice after the notice lane starts storing is stored once across the two subjects.
  From any other writer, an id of that form on another subject is keyed.
  Predictable repair, backfill and lane-control ids use the normal storage codec.
  Keep and receipt headers are authoritative only on listener-owned lanes, the listener's unqualified agent subjects and Dispatch's own form for a session.
  Only the first two carry an origin header: a copy on Dispatch's form was first published there.
  On other subjects, `KeepOf` returns only the stored subject as the origin.
  The relay also requires an owed receipt's id to belong to the listener's `envoy.receipt.` namespace.

- Only keyed listener admission reserves predictable future-copy room, while the original sender awaits acceptance, including when no session holds the role.
  One listener-owned builder supplies the takeover copy for actual publication and admission; the bus checks that supplied copy's bytes.
  Delivery of accepted mail checks the actual publication's bytes, not a hypothetical later copy.
  Preflight and publication count complete headers and body against `max_payload` and headers against JetStream's 65,535-byte header-block limit.
  Required metadata that alone exceeds either bound gets the typed metadata size refusal; a body already too large keeps its ordinary size refusal.
  A definitive retained-copy identity refusal logs an invariant failure and completes the sender report or log-only terminal disposition before advancing.
  A failed required terminal report retains the frame for retry.

- Every reader supports keyed storage before the deployment mounts the shared message-id key, including machine listeners until their logins end.
  A compatible reader reads both forms without a key, so removing the key permits clear writes but no downgrade below that reader-capable release.
  The deployment owns the file and its mounts.
  An empty path or a malformed key ends the start before anything is published, even when NATS is unavailable.
  While the file cannot be read, the listener makes no connection to NATS and tries again, and Dispatch refuses to start.
  Dispatch validates it at startup, `config check`, `migrate` and `migrate wait`, including with `DISPATCH_NATS_DISABLED=1`.
  Each NATS client retains its loaded key and reports availability and the first 12 hexadecimal digits of SHA-256 over the file bytes, never the contents or path.
  During mixed modes and for 72 hours afterward, duplicate storage and duplicate HTTP delivery are possible.
  A clear and keyed role keep can each use one of Dispatch's three tries, so exhaustion can take two hours rather than three, with a sender notice when those tries are used up.
  While listeners with and without the key run together, a withdrawal mark and a takeover's copy of one late forward can get two storage ids, so both can stand: a role message stored 55 minutes or more after its holder was looked up, whose role changes hands at that moment, can be delivered although its sender was told that it was not.
  The line `listener role send's forward was stored past its fence` names each such forward.
  A copy with no sender produces no sender notice.

- `internal/copyform` gives a message of the log the form in which every reader gets it: its id and digest, publisher, project and text, or the word that the text was too large.
  Whoever shows a stored message takes the form from there, so a session that gets one message by mail and by a page of stored messages sees one id.
  It takes only a message that `copyrules.ReadStoredFrame` admitted, and makes a copy of no other.
  It imports no NATS and nothing of fan-out, and judges no reader: its caller says which text the reader may see.

- A lane naming one role compares by its full canonical claim key, so genuine aliases share one claim without joining roles of different projects.
  Outside tests, the listener, `bus`, `internal/visible`, `internal/copyform`, `internal/cicopy`, the read service's `copies` and `calls` and fan-out's `route` and `logread` import `internal/copyrules`.
  Every listener path that delivers a stored frame, wakes a session for it, records its loss or takes a role from it reads it through `copyrules.ReadStoredFrame` first.
  The session reaper (`internal/session/reaper.go`) counts a gone session's stored messages without that door, because its count says what the stream held.
  A reader that delivers nothing may decode a stored message without the door, by its exact keys (`roleframe.DecodeEnvelope`).
  That door produces a checked `StoredFrame`; an empty value is refused.
  On subjects a session or program may publish itself (role, four-token agent and team subjects), the stored subject alone names the role.
  The door accepts one role claim's old and project forms and one session's three- and four-token agent forms; any other topic, any role mark, an unreadable topic or role field, or a doubled field of the envelope is refused as `forged_topic`.
  With `ENVOY_LISTENER_SOURCE_CHECK` on, the source rule judges a message before the door's answer is used, so one that both refuse is counted once, as `forged_source` or `topic_mismatch`, and a role mark on any other subject a session may publish names no role.
  A field is doubled when its key stands twice, when a key differs from its name only in case, or when the frame holds a `__proto__` key, because two readers can then read two messages in one frame.
  On every other subject a doubled field is no refusal of the door, and a listener reads the frame's envelope by its exact keys alone (`roleframe.DecodeEnvelope`).
  A role subject whose claim is invalid still reports `no_holder` about that subject.
  Publisher-owned copies, including the four per-session service forms and listener forwards on the three-token agent subject, deliberately keep their recipient topics and stay outside this comparison, and there the envelope's role topic, or failing that its role mark, names the role.
  Message routing and other topic families compare the old and project forms through `contracts.TopicForms`.
  Go code tells a per-session form and its session only through `contracts.PerSessionFormOf`, whose one table of the forms is `listenerwire/native`'s; a statement or configuration that reads one builds its pattern from the form's native prefix, or a test holds its literal to that prefix.

- `ENVOY_LEGION_KEY_POLICY=enforce` also decides who writes the registry of Legion's agents (`PUT /v1/legion/agents`, `/v1/legion/agents/sessions/{id}` and `/v1/legion/projects/{project}`): a Legion daemon's own broker token alone, and only for its own project.
  Every other caller is refused, and the registry keeps what it holds.

- Private routing is no `TopicForms` synonym: a session consumer's filter expands canonical record interests statically into their private physical forms, independent of current visibility or authorized projects, and the relay validates the wrapper, inner record subject and carried project, issue and type before enforcing the per-message private-project gate.
  That filter names the private form whether or not a subject of the stream takes it, so once the stream does, a session gets those records with no new registration.
  A record on a private subject needs no listing: its validated lane names the project, whether or not the private-project listing does, and the three gates above judge it by the session's projects.
  A session registered without a broker token names no project, so an ordinary listener drops each private record for it, and a service that needs those records registers with a token.
  Where nothing recorded a session's access, or its project check no longer counts, the record waits.
  A copy that was first published on a private subject is judged as that record, whatever subject it arrives on.
  The relay names no private origin to an edge listener's socket, which judges such a copy by the project that the record carries.
  The listener's durable, whose filter is every subject, acknowledges a copy stored on a private subject with no fan-out.
  The stream takes each private family by its own name and never `private.>`, so none is stored before its writers, its readers and its login level are settled; a private project's wake (`bus.PrivateLegionWakeSubjects`) is one that it takes.
  Two private filters of one session that overlap in part merge token by token and never into `private.>`, so its consumer takes private records alone, and no private project's wake.
  Dispatch reads a name it recorded, on whichever form, through `subjectnames`, the one place that joins these two rules.
  It reads a role's topic by its claim key (`contracts.RoleClaimOf`), as the listener's role lanes read it, so the old-form twin of a free-form role under a project is another role.
  It builds a role's topic there too (`subjectnames.RoleTopic`), under the role's own project or `_` and never under the project of the issue that the message is about, because the listener refuses a Legion role under another project and takes any other role there for a different one.
  A copy's publication id and order key stay in the old form, because two builds that write different forms of one topic can run at once, and a second form there would send a copy twice or let a later message to the role overtake an earlier one.
  A role's kept lane stays in the old form too.
  It keeps an issue's old and project names as two names: Dispatch publishes an issue's event once, under its project's name, and an event that an earlier build sent can have a copy recorded under each.
  A session's answers bind no recorded name: they read the rows of `event_recipients`, which hold the session's id.
  The recipients' catch-up pass reads that id off a recorded name in any of its forms (`subjectnames.SessionOfSubject`).

- A read of a session's own mail from the middle of the log names one subject in full, never a wildcard: the reader first lists the subjects that hold a message (`bus.Client.StoredSubjects`).
  nats-server stores a message that a client published on a literal `*` or `>`, so a listed name can be a wildcard: a reader leaves out each name that `bus.ConcreteSubject` refuses.
  On a stream of 65,536 subjects or more, nats-server reads each storage block up to a wildcard's next match, and every write to the stream waits for that read.
  For a full name it skips the blocks before the subject's first message and after its last one, and still reads each block between two of them, so a read starts as late in the log as it can.
  A read of the newest message is answered from the server's index, so it can take a wildcard.
  The read of the first message on any subject from a time on (`bus.Client.FirstSequenceSince`) can take one too: the server searches one storage block, which it loads where it is not in memory, since the next message is the match.

- The envelope, the shared constants, the Dispatch tool specs and the block schema are generated from `packages/contracts`.
  So is `launcherwire`, except its reader (`read.go`): the lines of the launcher's local connection, and the files of the requests that the `dispatch` command saves.

- The dead letter of a role message that Envoy kept is built only by `internal/rolenotice`, for the listener and for a role service.
  The package imports only `internal/contracts`, `internal/id` and `listenerwire`, so it links no NATS.
  Where the role lane, the relay, a takeover or a hand-over ends a message because its next copy does not fit, the listener writes the letter itself (`cmd/listener/origin_copy.go`).
  `internal/rolenotice` cuts a long field and refuses none, because a letter the bus refuses would end a message in silence.
  The role service builds each notice from what `native.StatedEnvelope` reads of the stored text, and from the text itself where that refuses it, because an older release can have stored a text that this one does not take.
  No dead letter gives the id of a session other than its reader and the session that its reader addressed, because the session that holds or held a role can be in a private project that the reader may not see.
  Before the listener sends a session's dead letter or a pending hand-over notice, it reads the stream's subjects, because a publish on a lane that no stream stores is lost with no error.
  Where the stream cannot be asked, the letter of a kept message stays owed.
  It stores the ids of a kept message's letter and of a pending hand-over's notice before the first publish, so that a repeat, also by another listener or once the lane changed, is the same message.
  `cmd/listener/notice_lane.go` has the lanes, `bus.NoticeIdentity` and `native.NoticeKeptMessageID` the ids, and `internal/rolenotice` the sizes.

- The daemon, another Go module, cannot import `internal/`, so a package it needs sits at this module's root, as `listenerwire` and `eventline` do.
  Every Go client of the listener's `/v1` API uses the bodies in `listenerwire`, and Dispatch and its load test call the listener through `listenerclient`.
  Two parts of the load test do not: `loadtest/rosterfront.go` is a proxy that passes a caller's request on, and the load test's shell scripts call it with `curl`.
  Nearly every package imports `listenerwire` and few call the listener, so the client stands apart: a change of it builds and tests its callers alone.
  The listener, Dispatch, the webhook intake receiver, the role service and the daemon write their lines through `eventline`.
  `dispatchwire/report` defines the public Go types for plan records, task workflow requests and snapshots, and report receipts.
  It also defines the bodies of the writes of a run's step, plan and attestation: the daemon sends them, and Dispatch's handlers decode into them.
  Dispatch keeps the storage and settlement of those records in `internal/dispatch/workflowstore`.
  `workflowstore` holds no server setting: a rule there that depends on one reads it from the context (`workflowstore.WithForwardMergeManualResults`).
  Each API route's handler, around its own layers (`throughLayers`), and each background loop that reads a task workflow put it there from `core.Deps` (`core.Deps.WorkflowContext`), so every reader of a workflow decides alike.
  Milestones are issue records in the same store, with dated writes and removals so the timeline can read what stood at an earlier time.
  The plan's writer sets the milestone's name, order, tasks and completion and can remove it.
  While Legion holds the plan only its architect can make those changes, and whoever can set the issue's due date can set the milestone's due date without changing the plan document or its approval.
  Public packages of aliases and forwarders stand for the listener's and the bus's internal code, so that Dispatch's tests and its load test need not import it, and each definition stays in the one place that describes it.
  The test kits among them are for tests alone: a kit that hands out the bus's raw connection or opens the listener's stores is a `testonly` Bazel library, so no shipped binary links it.

- `serverentry`, at this module's root so that the daemon's servers can use it too, is the entry of a server: a program that takes no commands.
  It answers help and `--version`, parses the server's own options, and refuses every other word before the server reads a setting or starts, so a job that names a word an old image lacks never boots that image.
  It imports the standard library alone, so a server links no cobra.
  It also holds what a program with commands shares with a server: the parse state and the settings accessor that refuses a read before parsing ends in a `testhooks` build, the logger constructor over the program's own handler, and the build identity.

- `listenerwire/native` holds the wire contracts of native delivery (subjects, the context id, records, digests, frames, the role lease read, the calls of a role holder, the push that tells it of mail, the calls of session mail, the reference of a CI event, the read of its text and of stored messages, the form of a message that a session sends itself, the role service's send, its hand-over to a listener, its question to one who holds a role, and its chain request and answer) and imports the standard library alone.
  Fan-out's copy headers and bodies, gap entries and checkpoint values are generated from `packages/contracts`, with shared vectors that both languages read.
  `presence` writes presence records by a publish to the key's subject on a NATS connection and a read of its acknowledgement (`internal/kvpublish`), so a native session's account, which has no JetStream, writes through the same call.
  `internal/kvpublish` takes an acknowledgement only if it names the stream of the write and, for a write at a stated revision, a number above that revision.
  It takes a refusal only if that names the stream of the write or no stream, and it sends no write whose stream it does not know.
  Any other answer leaves it unknown whether the write was stored, as no answer does.
  The listener writes one presence record before it answers a registration it accepts, and deletes a stopped process's; the role service reads them to decide whether a role's holder is alive and which delivery modes it takes, so a failed write is logged and counted but refuses no registration.
  The read service writes the records of the sessions on Envoy's native path, which no listener knows.
  Dispatch's NATS user may read the records and write none.
  `presence.ReadSession` and `ReadSessions` read named sessions from the stream's leader, and only their answer without an error says that a session has no record; `ListSessions` reads every session that has not gone, from any copy of the stream, for a list that may be a moment behind.
  `presence.StopIf` reads the one process's record at the leader before conditionally deleting it.
  A session's heartbeat to the read service, its answer, and that service's record of itself are contracts of `listenerwire/native` too.
  For a session whose presence the read service writes, the age that `SessionPresence.StateAt` judges by is not enough: a missing or old presence says that the session is away only while the service's own record was stored at most 90 seconds from the reader's clock, before or after it, and counts from at least 300 seconds ago (`presence.ServiceRecord.AbsenceKnown`).
  Otherwise the presence is unknown, since the service may have been away itself.
  The listeners of a stack share one record of the same form under a key of their own (`native.ListenersKey`), so that a reader can tell a stop of all of them from sessions that have gone.
  Each listener writes it while it reaches the store, also with no session, except the one beside Dispatch and a host's, which serve no session and would hide a stop of the others.

- `tests/models/way-a` is the model of fan-out, which copies each message of the log into the mailbox of every session that it is for: it holds the order of fan-out's writes, the takeover of a slice, and what each loss leaves behind.
  `modelreplay/waya` reads a trace of that model into Go values, and gives each step to the part of the code that is attached for it.
  The live tests of `internal/catchup/calls` attach the read service's call `list` and its renewals.
  The package's own tests attach fan-out: the loop of a slice, its start after a recovery with the pass over old mail, and the writer of copies.
  Its package comment names the steps of fan-out that no test carries out, and what is not compared.

- `internal/rolemailruns` plays the shared fault runs for role mail (`packages/contracts/fixtures/envoy-native/role-mail-runs.json`) on any client that implements its `Client`, against a model of the role service and of the host, on a virtual clock.
  Scripts whose steps the TypeScript player does not know are in `more-runs.json` beside it, and only this player plays them.
  Its own tests play a third of them on a sample client.
  They also give the sample one defect at a time, and the judge has to find each by the check that is for it, so a judge that sees nothing fails too.
  Two more right clients, the sample at a quicker and at a slower speed, play a part of the list each, so a judge that asks for the sample's own timing fails too.
  The ordinary tests play the calls that the file names, and the test argument `-every` plays all runs, and each fault at every call that goes out.
  `-every` also gives each search in `nativeclient` its full depth, for role mail and for the session's own, and a line that begins with `SEARCH` says in the log what it played.
  At full depth a search goes on after a complaint, since what lies behind the first one would else stay unplayed, and it names each kind of complaint once, with its shortest play.
  From the block `words` of the file it makes the runs of the host's words, such as a claim or a release, in every order, since no list of single orders is complete.
  The longer sequences are for the libraries: the sample client does not hold in all of them, so its own tests leave them out.
  A play can also ask a role service in place of the model (`PlayOn`): the script then moves that service's stores, and the judge goes by what they show.
  The library plays the runs so on the role service's own engine, with its stores in memory, and each call goes through the service's decoding and encoding (`server.AnswerCall`).

- `internal/sessionmailruns` does the same for a session's own mail (`packages/contracts/fixtures/envoy-native/session-mail-runs.json`), against a model of fan-out, of the read service's stores and calls, and of the host with what it saves.
  Each statement has two halves: what a library must not do, and what it has to do and by when, so the judge keeps a list of what is owed beside its refusals.
  The judge goes by what the library has been told on the present connection and under the present rights, and never by the clock alone.
  Nothing helps a library at the end of a run: the service answers what it is asked, and sends no message and no heartbeat of its own accord.
  Its own tests play every script on a sample client, and one in 127 of the runs with a fault.
  Where the list leaves two ways, a client that takes the other one plays the same share of its own runs, and each run that shows the way.
  They also give the sample one defect at a time, which the statement that is for it has to find.
  The test argument `-every` plays all of these runs, with each fault at each call, save, item of the host and live copy where it changes something, but for the heartbeats after a script's first hour.
  A run that misses its fault fails, and one whose fault changes nothing of what happens is skipped.

- `publish` stores the daemon's state lane and agent-input family in the notification stream, over the daemon's own connection and grant.
  The login that the auth service gives a daemon holds the state lane and not the agent-input family.
  It also holds the worker lane, whose subject `publish` refuses.
  A publication id ends in a nonce that the daemon stores in its outbox row before the first publish, so a duplicate answer is always the row's own earlier publish.
  A row that is sent again is stored once within the stream's duplicate window, which is as long as the stream keeps a message.
  A `Refused` answer never clears and an `Outage` can: a caller drops a row only on a refusal, so an answer that could be either, such as a lost acknowledgement, is an outage.
  The first publisher on a connection owns its error handler, because the server refuses a subject outside the grant only through that handler, and the error names a subject, not a publish.
  So calls on one subject go one at a time, each behind a flush unless it takes over from an open call whose answer was certain, and every publish to such a subject goes through the package.
  A call ends at its wait even while the NATS client is stuck in a write or a dial, and the send that it leaves behind keeps the subject's turn until it ends.

- `rolecaller` holds what a service that calls the role service needs: the subject and the header of its question who holds a role, and the summary that the listener gives a message.
  It stands apart from `listenerwire`, so a change of it builds and tests its callers alone.

- The listener's endpoints for Dispatch (`ENVOY_DISPATCH_ENDPOINTS`, off by default) belong on the listener beside Dispatch, under Dispatch's own NATS user or an entry of kind `dispatch-listener` for the same machine id: on a hub with logins no other grant takes their requests or sends their answers, and Dispatch's alone makes the requests.
  The handlers check no caller themselves, so on a hub without logins anybody who reaches it can ask.
  Dispatch depends on the five subjects and their contracts, not on the listener program, so a change that retires the listener first gives those subjects another home.
  The listener makes them with the code of its HTTP routes, so a route and its endpoint answer the same records alike, with the exceptions that follow, which keep Dispatch from acting for good on a wrong answer.
  The endpoint alone judges an item of a private project, by the session's entry on the bucket's leader, and alone keeps from a Legion daemon a message that holds anything of one, by the rule that judges a stored message.
  And for the target of a send, and for a removal that took a topic, it answers `unavailable` where the route goes on without a known-session record that it could not read or write.
  A removal that took nothing answers an empty list, and logs a failed write of that record as the route does.
  It does so too where it cannot read whether a Legion agent runs under the target's session, where the route goes on as if none did.
  Both paths make one decision (`decideSend`): a session with no entry whose plugin answers the relay probe is neither handed off nor woken, and a failed probe of it refuses the send.
  The resolve has no word for a standing entry whose relay subject has no responder: it answers `connected`, as Dispatch reads the route's empty state, and `stopped` where the request asks for a connected session alone.
  Silence on that subject leaves the entry `connected` on both paths.
  Before it acts, the resolve looks for a message that is stored under the send's key, as the route does for a keyed send.
  A stored hand-off is answered `handed_off`, and beside a stored copy for the session the resolve hands nothing off.
  It wakes the agent of a stopped session beside such a copy, as the route does: the listener may have handled the copy while the session still ran, and then nothing else tells the agent of it.
  Where the listener handles that copy only after the repeat, the agent gets the listener's hand-off and the repeat's wake: each reaches another reader, so neither is left out, and at worst a root architect answers twice.
  A repeat of a message that the stopped session had read wakes its agent too, for nothing: the listener beside Dispatch may not read how far a session has read.
  The resolve stores its own hand-off under that key too, so a repeat on either path finds it.
  A resolve whose hand-off the stream may hold answers the reason `maybe_stored`, also after a panic, so that Dispatch never takes a lost answer for a message that went nowhere.
  A removal takes the topic out of that record too, also for a stopped session whose interest row stands, by the rule of the route's own removal (`reconcileRemoval`).
  It asks the bucket's leader for that record before it names a session unknown, where the route trusts its copy.

- A session of `nativeclient` stores nothing in NATS: its heartbeat, its claims and its receipts are requests, and the services store what they say.
  Each role has one loop, which waits for no call, so a slow host or a stuck request of one role delays no other.
  A role's items go to the host in stored order, at most 16 at one time, and what the host's answers change stands behind one lock (`delivery.go`): the count of its "not now"s and the choice of the next item are one step, or the host could show a message past one that it put off.
  A receipt goes only once the host says that its own record of the item is durable, so a crash between the two brings the item again and loses nothing.
  A message that cannot be read goes to the host as such, and its refusal goes only once the host has saved that: after the refusal nothing brings the word again.
  A message that asks for a delivery mode outside the capabilities of the last heartbeat is refused when its turn comes, without a call to the host (`mail_mode.go`); one with the mark of a possible repeat still goes to the host, since a program before this one can have handled it.
  An answer counts only for the present rights and connection, but for one: a page answered `superseded` or `claim_again` ends the epoch that it was asked under also after the rights have changed.
  Each try of a claim, a look at the holder or a release counts for 12 minutes under those rights, also after its repeat has gone, and by what was known when it went out.
  A try of a page read, a receipt or a refusal counts only until its repeat goes.
  New rights stop what waits for the host in the step that publishes them: a later stop could end the delivery of a new connection that has read them already.
  What waits also stops before an old connection closes: a close can take long, and until then the host would get messages that were read over it.
  A gap that the host has not saved outlives its connection, and waits until the new read has got to where it was read: else it would pass an older message that the read brings later.
  Where a page that was not read from the first copy names a gap that no page has named before, the session gives the host nothing of that page and reads from the first copy: once a mailbox has been lost or restored, a new message can have a lower number than the place that was reached.
  What the row holds goes to the host first, then the gap, and then what that read brings (`numbering` in `delivery.go`), since a number no longer says which of two messages is older.
  A second such page before a read has got to its end has the next read wait like a call without an answer.
  If the connection breaks before that read is answered, a gap that is not saved waits for its old place as always, so a host that had no room for it gets new messages first: no page tells a restore from a message that expired.

- A session of `nativeclient` whose program runs in several copies says through `NewerCopy` whether a newer one runs, and the host decides what it does with that.
  The library holds back no message for it: which messages a stood-back copy may still hand on depends on what it follows, which the host knows.
  For a fresh word it sends its ordinary heartbeat early, with the presence and the mail part whole, since each heartbeat writes the presence anew.
  It sends none early while it pauses after a refused or unanswered one: the service named that pause, or is not there.
  A word stays until another comes, so a copy that was told of a newer one does not wake up because the service is silent.

- A connection never reconnects by itself, since nats.go would subscribe the subjects of the old rights again: the session dials a new one with `natsdial`, whose only bound is the caller's context, claims, and reads from the first copy.
  Its heartbeat names no address for the answer: the read service works it out from the session and the request's id, so no request can have an answer sent elsewhere.
  Once the host has heard that no heartbeat stands, the session reads the mail of each role that it holds as after a push, 90 seconds after its last read, until one stands: the service pushes only to a holder that it counts as live.
  A heartbeat stands once the service has taken it: a refusal begins that reading and does not end it, except `unavailable`, which counts as no answer.
  A message that comes around the answer to one that stands can take up to 150 seconds by the two periods, since the service's next push can be a minute away.
  A role stands still once a call of it has had no definite answer for two minutes, or once the host wants it, no epoch of it is held, and the host has heard nothing of any answer for as long (`unheard` in `status.go`): what holds a claim up need not be a call without an answer.
  The two minutes begin anew whenever the session begins or stops having something to do for the role (`anewAt`), and where it stops, a standing still ends in that moment, also while a wait that the service named goes on.
  Only a page of its mail ends the silence of a role that wants to read: a `held` or a `claim_again` is no step of the mail, so a role whose claims go round without a page is told and logged after two minutes (`silences` in `status.go`).
  What only describes the session never costs it its presence: the contracts' rule fits each such text (`native.FitPresence`), and the log names the field and its length, never its text.
  An id of the session or of its process is never changed, so a session with one that does not fit does not start.

- What a session of `nativeclient` knows of a role's lease is one value of facts (`lease.go`), with no clock, no connection and no lock.
  Events go in, each with its time, and three functions work out what the mail is told, what the host has to believe and which call is due.
  The state decides which call is due, and never an occasion that a branch lists: a role that the host wants, that the session does not hold, that its rights allow and that nobody holds against it always has a claim that is due, or a call that the claim waits for.
  An event returns what differs from before, and the role's loop (`holder.go`) carries it out in one order: it stops the mail, tells the host, and only then asks `next` for a call.
  `next` changes nothing, so it may be asked at any time.
  The loop hands the call back to `sent` as it came, and cancels each call that `next` no longer names among those whose answers count.
  The random part of a pause comes in with the call that went out: if `next` drew it, the time would move each time somebody asks.
  The value keeps what happened and when, and the few things that it concludes when an answer comes are those that the rules tie to that moment.
  It also keeps the last step that it gave the mail, and names a step only where it differs from that one: a step that a forgotten try had brought is given again.
  The time until which a release waits for the host names its epoch, since a wait that belongs to an older epoch would release a newer one too soon.
  The pause between claims of the library's own accord is counted back from when the last ones went and what gave a reason for them, since an answer that comes later cannot correct a stored count.
  Only a repeat carries its count (`run`), on the try itself or on a call that could not be sent.
  `judges` alone decides what an answer is worth, `decides` alone ends a wish of the host, and `placeUntil` alone says until when a call has the one place that a claim, a look at the holder and a release share.
  A call that could not be sent is not among the calls, and holds back only the next try of sending.

- Only a definite answer for the present rights, or a page that ends the epoch it was asked under, changes what a session of `nativeclient` knows of a role: no answer, `unavailable` and an answer that cannot be read change nothing.
  One thing an `unavailable` can say: the epoch of a holder of whom nobody knows if it still runs or if the session may see it (`findsEpoch`), and a claim by force goes at once and names it.
  A claim by force names the epoch that the look before it gave, also that of a free role, since the service refuses a claim that comes after somebody else has taken the role.
  Where that look finds nobody, the claim goes softly first, since one that names no epoch and is held up on its way would take the role from a session that has got it meanwhile.
  Only the refusal of that soft claim without a name shows that a session which the caller may not see has the role, and then one claim by force goes without an epoch, in that moment or not at all.
  It does not go again by itself: the role is looked at first, and a soft claim follows.
  Once a refusal of the soft claim has named another holder, the wish goes on as a soft one, and no claim by force follows.
  A claim serves only the wish of the host that it was made for: once the host gave the role up or asked for it in another way, it does not go again, and a late `held` counts only if the host still wants the role.
  After an epoch has ended no answer that names it makes a hold, and what the host has handled goes out under the next epoch.
  Nothing is owed any more once the role has gone to somebody else, or once a release of it was answered `done` and the host does not want it again; rights that do not reach the role's project for a time end nothing of it.
  An answer that names a higher epoch than any known one counts however old its question is, and one that names a lower epoch counts only if it answers a look that went out after the higher one was known.
  While the session holds the role, such a lower epoch ends nothing: one soft claim goes, and its answer decides, since without mail nothing else would say that the hold is gone.
  An answer that names no epoch speaks only of what the library knew when its call went out, so a slow `no_lease` ends no epoch that a faster answer has named since.
  If the service still names an epoch that is over as this process's own, as after a restore, that epoch is released and the role is claimed anew.
  A claim that went out can win until it is settled (`canWin`): by its own answer, by a look at the holder that went out ten seconds after it, or by a look that names an epoch no answer had named, where it is the only claim that can have won it.
  A new epoch belongs to one of the claims that were out when the look went, so it settles the last of them only once the others have had their answers, and not because the others have grown old.
  From the moment at which the host ends the session no claim goes out, also none that was only waiting for its turn.
  The bound of that end is the host's, also where it is longer than the library's own, and a second end can only bring it forward: the goodbye keeps its share, or the session would count as live for minutes after its program is gone.
  While there is no connection the goodbye could not go either, so an end whose roles are not done waits for each new connection, up to that bound.

- A restore of the role service can bring back an older lease of a role that a program has let go: the session then holds the role again, and the program may hear nothing of it.
  So `nativeclient` looks at each role that it has asked for and does not hold, also one that it never won, for as long as the program runs, and gives it up where the session holds it (`isUnseen` in `lease_due.go`).
  A look goes with the first heartbeat that comes 5 minutes or more after the last one, so every 6 minutes on a standing connection.
  That one slow look covers every way in which such a lease comes back, with no rule for each of them.

- In `nativeclient` a wish of the host for a role ends with a definite answer to its own claim or to the look before a claim by force, and never with the word `lost` alone.
  A look that went out after the wish ends it too if it names this session, or a holder who keeps the role while the claim has to wait.
  No wish ends as lost while a claim of this process can still win: the look or the refusal that says so went out five seconds after every claim that has no definite answer, whatever its word, connection, rights or mode (`outlasts`).
  Only a wish that a late `held` has granted once ends also while such a claim is out.
  `unavailable` is no definite answer, since the service can have stored the claim all the same; a look from after it settles that claim.
  A refusal keeps the wish open where its holder has handed the role back or is another process of this session, whoever an older look names, since neither says when it was true.
  A claim by force that is refused in the name of one who is not live, of the program's last session, or of nobody, goes on as a soft one.
  Each wish that is answered with a hold brings its own `held`, also where the session held the role all the time, so a host tells a new hold by `HeldSince` and not by the word.
  After a `not_allowed` the host's word stays, as a soft wish, and nobody is known to have the role until an answer under rights that allow it.
  An overtaken `held` answers the wish without saying who holds the role: the value keeps only that it came, and what is known then decides, also later.
  An overtaken refusal of the last try counts as no answer where what is known would end the wish and the refusal does not say so too: a soft claim goes at once, and its answer decides, since that claim takes nothing from a session that keeps the role.
  Where a claim has gone again since, a `held_by_other` for the earlier try ends no wish and names nobody: if the session held an epoch when that try went out, the library stops for that epoch and looks for the holder, as after `superseded`.
  No epoch is held again while a release of it is on its way, since that release could arrive late and free the role: a claim waits until the release is answered, or for five seconds where a higher epoch is known.

- What a session of `nativeclient` decides about its own mail stands apart from what it does (`inbox.go` for the copies, `follows.go` for the topics).
  That code knows no clock, no network, no lock and no goroutine: it takes an event and the time, and says what is due.
  So a test plays every order of a few events against it in a second, and a fault in the order of two answers shows there and not in a play of whole sessions.
  What comes under another number, from another store or under older rights is judged there too, so the loop that calls the service carries out what is due.
  A list, its position and stay, its answer gap and its loss notices cross the host boundary in one durable save, so a restart cannot keep the replacement list while losing its warning.
  The host supplies the saved start of possible missing mail before mail opens; a later heartbeat cannot narrow a loss that is already open.
  The host marks a waiting follow whose topic it had before, and the library uses that mark up only in the save that tells the agent of the loss, so a topic lost with its list is told also where no saved list proves it.
  Where a receipt's answer and a page from the start cross, the lower place counts, since a restore may have set the service back: a message that comes twice is known by its id, and one below a place that no longer stands would never come.

- What a session of `nativeclient` knows of its messages stands in one part (`messages.go`), and the place of a receipt, the numbers of the refusals, the number at the host and the forgetting are asked there alone.
  Each fact on a message stands once.
  Its numbers and its end are on its record, and what waits, is with the host or was put off stands in the row: a number that a second list repeats stays behind there when only one of the two hears of a change.
  A message can have several numbers in one mailbox, and its lowest and its highest answer different questions: the lowest holds the place until the message has ended, the highest says when its id may go.
  Each number carries its mailbox, so a change of the mailbox changes no record, and what was known holds again when that mailbox comes back.
  What a page or a live copy that was dropped has said counts too, since nobody else says it: such a message holds the place until a page has gone over its number whose read went out after that word, and until then one read from the start is owed.
  That also holds for a number at or below the answered place, since the service can have been set back without the part's knowing.
  A mailbox that was set back can keep its id for a while, and then one of its numbers can belong to another message: the one that has lost it holds no place by it and gives none, once the host no longer has it.
  A page takes a number only from a message whose word is older than the page's read, since a word that came while the read was out can be the newer one; it stays, and one more read goes.
  A live copy of another message under a known number settles nothing, since after a set-back the log places do not say which of the two has the number now: until a page has gone over it, no receipt passes the number while the host still has one of the two, and no refusal goes under it.
  A refusal goes only under a number that a page, or a live copy in line, has shown for its message.
  Whether the host takes the mode of a message is asked when the message comes and again each time it goes to the host, since the modes can change while it waits.
  The library refuses by the mode only what came live.
  What a page brings goes to the host each time, also after a "not now", since the host of an earlier program can have finished it.
  What the host has put off comes again only once nothing later of the same mailbox is open, also where a new read brings it back.
  A gap stands before the copies of its page that the host does not have open, so the row alone says what is later than it.
  A "not now" says only when its message wants a read, and of all that asks for a read from the start the earliest moment counts: one that is owed already waits for no "not now".
  A message that was refused, and a gap that was saved, are known while the program runs, so neither reaches the host again when the service is set back.
  A live copy of which only the mailbox and the number can be read holds the place by its number, until a page has gone over it whose read went out after that copy.
  The live entry of a gap, and the last lost number of a gap that only a dropped page has named, hold the place in the same way.
  What the page of an older read brings goes to the host at once all the same, so a stream of damaged copies keeps no mail back.
  All sessions share the numbers of a mailbox's stream, so a hole in them says nothing of a copy that can still come to light below the place.
  Of the messages that it has forgotten the part keeps the last 256 numbers and falls back to the greatest one below such a copy; after a restore that goes back further, the place is unknown until the next copy is finished, as at a first page.

- A reading that a session of `nativeclient` begins anew on the same connection drops what waits in the row, and the service can have lost such a message meanwhile.
  Only a reading that a dropped live copy asks for leaves the row as it is.
  So what the host has put off, and what a dropped page has brought, stays in memory until the new reading is through, and comes from there if no page shows it.
  A message of a dropped page does not, where the new reading passes its number without it: another program has confirmed it, or the session may not see it any more.
  Where another message has that number by then, it does come, since the number says nothing of it.
  A new connection, new rights and a sign-in that is owed keep nothing, since what the session may see can have changed.
  Another mailbox identity keeps nothing either, since the service tells of a gap for what such a mailbox lacks.

- The service keeps at most 32 gaps for a session of `nativeclient` until the host has been told of them, beside which only the loss of a store or of a list has room, and without room for another one it refuses the session's list and answers each read with these gaps alone (`fullrecord.go`).
  So a refusal that says so starts one read, also while the sign-in has no answer, and the receipt for the gaps that the host has saved goes out before the first ordinary page: that page comes only once there is room.
  Beside the gaps only the wait that it names counts of such a page, and nothing else goes into that receipt, since the session has no place yet that it could name.
  Before this connection has signed in, a loss of the session's own mail on such a page names the topics too, since they may have collected no mail, and the answer to the sign-in that would say so waits for the room.

- Two copies of the service can differ for minutes, as in a rollout: one answers a call with another mailbox, and the page of the next read names the first one again.
  So a call that was sent elsewhere goes to the same mailbox again only with growing pauses.
  They are counted for each kind of call and each mailbox, and only an answer that says how such a call went ends them.
  The page of a read that names no mailbox does not, since it can come from the other copy.
  A page of another mailbox than its read named, and another mailbox for a read that named none, count as answers that cannot be read, and a page that ends below the number that its read asked for owes one more read, as one that says `more` does.
  Behind such a page a live copy in line still goes on to the host, and behind one that says `more` it waits for the next page.
  A page that answers a read after a number gives the host none of its copies at or below that number, and its gaps are taken as always.
  The loop writes each such copy into the log.
  A receipt that is answered for another mailbox than its own confirms nothing.
  A read, a receipt or a refusal that is sent to the very mailbox that it named has no answer that can be read, and holds no other call.
  A right service sends none of them, and one that is wrong must not be asked as fast as it answers.

- A refusal keeps no number of its own: it goes under the lowest one that the present reading has named for its message, and never under one at which something tells of another message.
  Once a page has gone over that number without showing the message there, the refusal holds the place no longer, and it goes only if the message comes under another number.
  A live copy that shows another message under the number does not settle that, and asks for the page.

- Each call of a session of `nativeclient` about its topics changes one list that the service keeps for the session (`follows.go`, `follows_recovery.go`, `follows_removal.go`).
  The repeats of one list call are one call: the first answer that settles anything ends it, whichever of them it answers, and settles only what that one carried.
  So the loop hands on the answer to each of them until the call is over, and one that it gives up counts as answered with nothing.
  An answer to a call that was given up ends the tries of that call alone: the pause and the tries of the sign-in after it stay, since the end of the session has to name the list that one of those can still store.
  For the same reason a `bad_request` ends its own try alone, also where the call was given up.
  What the list is doing is asked in one place (`state` in `follows_recovery.go`), for a first try and for a repeat alike, so no try passes a question to the host or a save that holds the next list.
  A sign-in takes the place of each older call that is none, so the answer to such a call changes nothing; it still names the list that an end of the session has to name.
  A wait that the newest call hears before the sign-in has gone out holds the sign-in, and once it is out, no wait that an older call hears holds its repeats.
  A list goes again only after 10 seconds without an answer (`RepeatList`), since the read service works on a call for up to 9 (`callLimit` in `internal/catchup/list.go`), and would else do the same list twice.
  A live copy of a log that the session has left starts no sign-in by itself, since such copies still arrive after a restore: the page of the read that it asks for has to name another log than the session's, or a heartbeat that went out since.
  A page decides on a log only behind such a copy, whichever old log the copy named: while two copies of the service name two logs, each page would else bring a sign-in, and each sign-in a page.

- A session of `nativeclient` names in its lists the sessions that it replaced, and the service alone says what becomes of their mail (`replaced.go`).
  A `start` names every one that the host knows, or has no `replaces`: the service takes the names for all, so a part of them would cost the others their unread mail after a restore of its records.
  Where only some lack an answer, they follow in a list of their own once the `start` is `stored`, and one that is told to try again goes again in that way, which is no new sign-in.
  A session that replaced none says so with an empty `replaces`, since the service asks for the names at every heartbeat until a `start` has them.
  While a name has no answer, the session's own mail waits, because the mail of a replaced session comes before it, for a minute at most from the first `start` that was `stored`.

- A session of `nativeclient` reads the mailboxes of the sessions that it replaced beside its own, with one read and one receipt for all (`otherboxes.go`).
  Each mailbox has its own numbers and its own place, and what became of a message is known once for all of them, so a message that lies in two comes once.
  The service alone says which mailboxes are read, in a page, a heartbeat or a receipt, and only an answer to a call that went out after the last change of that set can change it: a late one would bring back a mailbox that is gone.
  A new mailbox sets the reading of the own one back, as does a name that is taken after it had no answer, and own mail comes again only with a page that names the own mailbox, which the service does once the other mail is out, or after a minute.
  A page that was asked for before a mailbox came, and that lacks it, counts for nothing.
  So the library has no clock for that minute, and a live copy of the session's own can't pass the mail of a replaced one.
  A handled copy of a replaced session's keeps its place among the open calls until a receipt covers it: if the program is lost, at most 16 messages that were handled come again.
  One that the present reading has not reached takes no such place, since no receipt can cover it yet and the mail before it would wait for good: after a lost receipt and a new connection, 32 can come again.
  Where a mailbox goes, what the host has not been given of it is dropped, and its open calls, its gaps and its refusals stay, since the same mailbox can come back.
  A dropped message that the own mailbox has too is read again there.

- A project that a `nativeclient` session loses takes its waiting mail along at once, whether the service's word, a page that counts for nothing or the rights of a sign-in say so first (`lostprojects.go`, `withheld.go`).
  Such a message stays unfinished without its text, so no receipt passes it, and a reading from the confirmed place brings it once the project is back under the same rights.
  Under rights without the project the service leaves it out, and its place is passed like that of each other hidden copy: then the host hears from when to when mail may be missing.
  Rights that name their projects hold none once the last one is taken away, while those of the kinds `all`, `person` and `public` never name any, and nobody can see from them what they hold.
  So `NewRights` hands the difference on, and an empty list alone says nothing.
  A word can be older than a right that came back since, so it takes the project only where its log number is above the first list under the present rights.
  Each word leads to rights that were asked for after the host has saved it, and only a list that is stored under them settles it: a crash before that leaves it open, and the next start settles it.
  An answer that only names the list which the service has can name one from before the word, so the list then goes once more.
  A word is known by its id alone, since its time and the host's come from two clocks, and its number is confirmed once a saved record has the id.
  What an answer to a list says of projects is taken in with the save of that list, and a loss that comes meanwhile after it, so each record fits the list beside it.

- Mail that an operator gives again, or that a server brought late, stands beside the ordinary mail of a `nativeclient` session (`givenagain.go`).
  A message counts once for each time at which it was given, so its id and that time together are its key, and nothing of it touches a place, a number or a refusal.
  What was given at one time out of one mailbox is a stretch, for which the service keeps one number.
  So a receipt names the last copy before the first one that is not finished, or a crash would lose what the host has put off.
  A message that left the memory unfinished, as at a lost connection, goes on holding its stretch until the page of a later read brings it again or names a higher copy without it.
  The flag of a heartbeat starts a read only where nothing of it is known or where such a message has left the memory, and each answered receipt starts the next one: a flag alone would bring a read at every heartbeat while the host works.

- A mailbox holds only a reference to a CI event, and a session of `nativeclient` fetches the text once the reference is the next message for the host (`cievents.go`).
  So its order, its place and its receipt are those of each other message, and nothing of a CI event passes the mail before it or is passed by the mail behind it.
  The lookup names the copy that holds the reference, since the event is owed also after the agent has ended the follow.
  The store of the events must not hold up the other mail: after 30 seconds without an answer an event goes without its text, and from then on one lookup a minute may hold the mail for 5 seconds.
  Only a definite answer ends that, and no new connection does, or a connection that breaks again and again would begin the 30 seconds anew.
  An answer that names the lookup and cannot be read is a definite one, since a single event that no release can read would else look like a store that is silent.
  A copy that is not for the session is settled alone: where another mailbox of the session holds the event too, the library asks for that copy next.
  It does so also where the first copy's text has ended, since the other copy can still have it.
  An event whose copies are all not for the session never reaches the host, and no receipt names it as handled: a later session compares its conversation with the last message that the host was given.

- Where the program of a `nativeclient` session goes on in a new one, the old session says what it has handled and no answered receipt covers (`handover.go`).
  The service knows only what receipts say, so without these ids the new session would show such a message once more.
  The new session counts them as finished and not as handled by itself: a later session of the same agent would else compare its conversation with a message that this one was never shown.
  Its first list waits for them, since that list brings the mail to it, and for the two ends of the old session, which would else take the mail back.
  A sign-in of the old session that the service stores after the new one's first list takes the mail back too, and no library can call it back.
  So the old connection stays for up to 30 seconds while such a sign-in or an end has no answer, and ends the list that it makes.
  It ends no list that an answer names only after the host's word, since that can be one of another program of the same session.
  A message can lie in a replaced session's mailbox and in the own one, so a handled one stays known and passes on until the own mailbox is read to its end and an answered receipt covers the message there.

- The answer to its token's request alone says on which path a session of `nativeclient` is, and in Go the host's own `Dial` makes that request.
  So `ErrOldPath` from it ends the session's connections.
  `ErrPathUnknown` stands for an answer that names no path and says why, and a `PathUnknownError` carries that reason: the session asks again after 5, 10, 20 and from then on 30 seconds, each up to a quarter longer, and tells the host each reason once.
  `ListHeldError` stands for a session that is not let in beside an older connection of its own under another list of projects, as after its program started again with one project more: the session asks again after the same pauses, and tells the host once what kind of thing differs, and no project's name.
  After any other error it asks again with the shorter pauses of a lost connection.
  A connection that stands goes on in each of these cases, since the service serves it until it ends.
  A session that has left the path is not used again: what its agent changes on the old side would stand beside the changes that this session still holds, and the next start gives only what still waits.

- A list of a session of `nativeclient` that others always overtake goes again at once after the first `changed` and then with growing pauses.
  The count and its pause belong to what those lists carried: they end once all of it is stored or nothing is left to send, not at a sign-in that is stored in between, else two programs with different rights would store against each other without a pause.
  For the same reason no token cuts a pause short, neither the one after a `changed` nor the one after a `no_list`, whether the list or the mail heard it.
  A list that only states the rights asks at once for a new token where nobody has met those of the newest list before; an owed one waits out its pause first.
  A new connection ends each other pause that the library makes before an owed list, since no page comes there before that list is stored.
  Only those after a `changed`, after the `no_list` that one change hears again and again, and before a repeated `saved` go on, else each token that brings a connection would be a way around them.
  They go on over each change of the session's own rights too, also one that no token brought, since the rights that a token takes can differ after each `changed`.
  So the first list under new rights, and the mail with it, can wait for the rest of a running pause.
  A whole list that hears `no_list` goes at once for each stay that is new to the recovery, and a stay that was named before counts, since two copies of the service can name two stays in turn.
  A change that hears `no_list` again after the recovery's sign-in was stored waits longer each time, or one service that is behind would bring a round without a pause.
  A `changed` that names the very base of its call leaves that call's pause running, since no right service sends it; only a whole list can hear it, where the list of its base is in force again, and the sign-in follows at once.
  The lists into which one was split because it was too long share the pauses after a `changed` once one of them was overtaken, or each part would begin them anew.
  A part that only names topics as saved counts like the others.
  That can cost the topics of a later part one more pause, of 30 seconds and up to a quarter more, before they are followed.
  An owed list between them that others overtake is none of the parts, so it leaves them no pause once it is stored.
  The topics that the host gives back meanwhile for a lower list count as parts too, but no new wish of the agent.
  A topic whose confirmation was overtaken keeps the running pauses also as a follow that the host gives back, and as a confirmation again once that follow is refused as too long: it has been left to send all the time.
  `ended` to a list that ends nothing counts as an answer that cannot be read, since otherwise the next list would go as fast as the service answers.
  A refusal that no list should get, such as `no_list`, waits for the next regular heartbeat as `bad_request` does.
  A list that already has the program's own rights leaves none to state, so a waiting change goes on it at once.
  The service alone counts the bytes of a call, so ends that are too long together go out again as half as many until it takes them, and a follow is dropped only if it was refused with nothing beside it.

- The confirmations of removals (`saved`) of a session of `nativeclient` have a count of their own: a list that goes only for them waits longer after each such call that did not settle them, until a `stored` under the log that the session is on names no removal and adds no topic.
  They go beside each change of the agent and hold none back, also where a list that was too long is split.
  That count belongs to those calls and to no topic or answer, since a service that is wrong can name another topic each time, or name it in the answer to another list in between.
  A follow that is too long by itself while a confirmation waits is not refused: the removed topic still takes up room at the service, so the follow goes again after the confirmation.
  The parts of too many confirmations count as one: a right service answers each of them with the removals that are still open, and only a removal that a part had confirmed, or a new one, counts.
  A `stored` that ends the count leaves no pause behind, so a wrong service that sends one in turn with a `changed` that names two removals at once is still asked as fast as it answers.
  In another case the calls double: a `stored` puts off a topic nobody follows, another one each time, in turn with a `changed` that names a removal, and each topic waits the time that the service names and brings two more.

- That the list of a session of `nativeclient` was lost is a mark of the library alone: it has the host save the mark before it asks for the topics or sends them, and ends it with a word of its own once the session's own mailbox has been read to its end, or together with the gap that the list's answer names.
  No other save ends it, since a crash after such a save would leave the agent without the topics that collected nothing.
  Where the host does not know what its agent follows either, the save that says so empties the saved list and keeps its number, so a list that the service has after all is told topic by topic.
  The word that the host gives for a lost list, its topics or that it knows none, counts for the stay that the service named with the loss: once the session has moved, the host is asked again.
  A move between the two paths ends the session's library, so what the other path has answered or ended meanwhile shows in what the host gives to the next start, and never in one that runs.
  The agent can end a topic just while the host is asked, and the end can come after the names, so a waiting follow that they leave out can go out once more before the end removes it.
  A repeated follow has the host's mark that the topic was followed before only if the follow that waits has it, so one without it shows that the host no longer has the marked one, and the topic counts as new.
  The whole list that a loss asks for stands in one value that the next loss replaces, so the answer to a later whole list settles no follow that only an earlier one carried; the mark of the loss and its number live on until the session's mailbox has been read to its end.
  It carries every waiting follow whose topic it names, as that follow stands when the list goes out, so its answer settles also the one of a topic that the saved list had already.
  Behind the other topics it also names each one that the service has put off, since the service notes a gap only for a topic that the whole list names; a new follow waits for its own call.
  A follow that comes after the names of the host waits too, also where the saved list has its topic: the names are the word of the host, and it may have just ended that topic.
  After a start each follow that the host hands over counts as put off: nothing that the host keeps tells such a follow from a new one, and one that is left out loses its messages without a word.
  It takes no place from another topic: the service never refuses a whole list for its size, takes the topics in their order as far as they fit, and refuses each other one as `list_full`.
  So a topic that was followed for the very first time just before a loss can bring one more word that messages may be missing, if the program has started since and the service could not judge the topic at once.
  A new token counts only as long as the rights of the list stay those that it was fetched for.
  The host keeps no name of the list that an end could use, so the end of a session names the newest list that an answer has named in this program.
  It waits for a sign-in that is out, since the answer can bring another name, and never sends that sign-in again: a repeat would give the ended session a list.
  Where that sign-in is still stored, a receipt that waits for a page gets one, since the session is signed in then; once the end is out, nothing else of the session goes or counts.
  The join lets the end of the list go by itself once nothing that can still come is waited for, or at the bound, so no loop has to hold it back.

- What a session of `nativeclient` tells its host about its topics comes from comparing the service's list with the one that the host has saved.
  The saved list counts as it will stand once the waiting saves are through (`willHave`): a save can fail and come again after the next answer, and what the host has by then would not show that a topic was lost.
  The host is asked for its topics only once no waiting save changes what it would give: a change that the save strikes would leave a topic that nobody asks for again, and a topic that the save brings would be missing in its answer.
  Each list is judged when it comes, against the list before it and the wishes of that moment, and lists that wait behind one save join what was found of each topic: judged at the save, an old wish would explain a later change.
  A topic that one of them lacked is told as back all the same, since its messages were not copied for a while.
  A topic that an own try brought without a word goes without one too, unless a waiting follow says that the agent believes in it, the host has heard since that follow that the topic is on again, or the host has saved a list that has it.
  An own end explains a loss that came before it only as the agent's last word on the topic: with a follow behind it, the agent has to hear that the topic was away.
  A refusal that no change of the host asked for is told once, by what was told and with which save, not by what still waits.
  After a move the service names topics of the old path that no call carried, and it names them once, so the save of that answer already holds a follow for each one that has to wait and a notice for each refusal.
  A list of another stay is not compared, so the saved list names the topics that came with it without a word (`untold`), until the service says that the move brought them; a record without that field has none.
  A topic that a joined save tells as on again is no longer one of them, or the word that the move brought it would tell it twice.
  But a topic that a waiting save tells as on again is told as gone where such a list lacks it, else the host would go on believing in it.
  An older wish of the agent explains a difference only while a call that carried it may still have been taken: else the topic comes from another program, and the agent hears of it.
  The session's own names and those of its subagents are told neither as taken on nor as taken off, since the service leaves them out of each list without a word.

- Where the service takes a topic off the list of a session of `nativeclient`, the host's save of that word ends the agent's earlier follow of the topic in the same write, so no restart sends it again; a follow that the agent makes afterwards is a new wish.
  The list in that save no longer has the topic either, and no older list brings it back, so a later start still hears it when another program follows the topic again.
  A list is newer than the last answer that named the removal if it answers a try that went out after that answer had come, or if it has a higher number under the same log: once a log has lost its end or is another one, only the order in time tells.
  A heartbeat goes out after the answer whose list still waits for the host, so a removal that it names is newer than that list, whatever their numbers say.
  Where no list is in force a heartbeat names no removal, so it does not show that the service has stopped telling of one.
  A heartbeat that names another log is read for its removals too: once another program has confirmed one, no answer names the service's reason any more.
  Before the first list of a program whose host has saved no place none is read, since a save of the word needs a list with its place; such a host hears that the topic is gone, and not why.
  Only a list that the service has stored for a follow of the topic keeps it, whatever its log and its number, since leaving it out there would lose that follow without a word.
  Until that save is done the marked follow counts for nothing: it explains no difference of a list.
  The topic counts as off the saved list as soon as that save waits, so the library does not follow it again itself: the host's save says that it is gone, and only a new wish of the agent brings it back.
  Only a heartbeat that confirms the host's saved number and write advances the evidence times, since fan-out may not yet have read a newly stored list.
  A wait that the mail part of an answer names holds back only the extra heartbeat that would go for the mail alone; each regular one goes, since the service counts a session without one as gone.
  The longest such wait stands, also over a new connection, until an answer says how the mail stands.

- The loop of a session's own mail (`mailloop.go`) carries out what those rules say is due.
  How fast its calls leave, and when the mail counts as standing still, it decides itself.
  A wrong service can answer in more ways than the rules foresee, so calls of one kind whose answers settle nothing go 64 in a row and then 24 a minute (`mailpace.go`).
  Each kind counts for itself: with one count for all, lists that settle nothing could take the places of the read that brings a message.
  An answer settles something if it brings a message or a gap that no page of this connection has shown, ends a wish of the host or a refusal, confirms what the host has finished, or names a wait for the next call.
  So does a page that takes the reading of its mailbox further than any page on this connection had, whatever it brings: thousands of messages can be hidden from the present rights, or known already.
  And so does a receipt that moves the place further than any before it on this connection, or the place at the service would stay behind such pages.
  A service whose pages go further without end is not held, since from outside it looks like a right one.
  How many calls a right service causes in a row has no limit, since the wishes of the agent and its unread mail decide it, but each of them settles something.
  A call that waits here counts as one without an answer, so the rules repeat it.
  The first refusal of each message waits for nothing, and a new connection and the end of the session each begin a count of their own.
  The end of the list is never held here, since it has to go each second until it is answered.
  One goroutine owns the rules' state: each answer, live text, heartbeat and word of the host is posted to it, so no two of them change that state at once.
  A second one makes the calls of the host for this mail (`mailhost.go`), so a host that is slow or does not return holds up no read, no receipt, no heartbeat and no role.
  It looks once more before it gives an item: new rights and the end of the session stop a give that was decided before them, or the host would get mail that the session may not see any more.
  An answer of the host counts at the moment at which it is given, inside the call or later, and the number that it gets back is counted in that same step.
  A `Save` is asked for one at a time and holds back no mail, except where the rules wait for the mark of a lost list or for a topic that is told as restored.
  The rules number their calls and the wire does not: each request has a random id, since two calls of one session answer below one prefix and an earlier program's answers can still arrive there.
  A live text whose headers are damaged is never refused: its number leads to a read, which brings the whole message.
  New rights cut the connection off in the step that publishes them, and what arrived over it afterwards counts for nothing.
  The loop hears of a new connection before the answer to its first heartbeat is read, or that answer would count for nothing too.
  Each new connection sets the row of pauses of every open call back to its start, whatever brought it, and ends the wait after a `no_list` of the mail or of a whole list; only a wait that the service has named and the next try of the list's end keep their time.
  The rules cannot see why a connection is new, so the loop tells them whether the host has set rights since the last one: rights that are set anew answer the library's question for a token, also where they are the same as before.

- An end has two parts: first the open items, their receipts and a sign-in that is out, then the ends of the presence and of the list side by side.
  The first part also reads on, beside open calls too, as long as a page has still to show a refused or a handled message of the session's own mail, since neither the refusal nor the receipt can go before.
  What such a page brings else stays in the row: the host does not get it any more, and it holds the place.
  A sign-in that another log asks for holds such a page no longer, since the end lets no further list go; after `no_list` or new rights it does.
  The rules of the topics let the end of the list go, but know the session's own mail alone, so the loop tells them as long as a role is not through: else the list would end before the presence.
  The second part keeps a share of the time, so a host that never answers cannot cost the session its goodbye.
  Both bounds stand on the session and not in the call that waits for them, since a second end with a sooner deadline moves them while the first one waits.
  In that part no heartbeat with a presence goes any more, and a connection that comes gets both ends together, once the pause since their last tries is over.
  A goodbye that could not be sent had no try, so it goes with the next connection without that pause.
  A connection that comes late shortens the pause of both ends to a quarter of what is left, or a second try would no longer fit.
  Only a role that still has something to send holds the goodbye for one pause there, since its receipt goes first.
  A heartbeat that is still open when the goodbye goes can write the presence after it, so the goodbye goes once more after that heartbeat's answer, unless a later try has done so already.
  Where the host names the time of the end, the second part also has what the first one leaves, so a network that is away for a moment does not cost it either.
  What the host and the operator hear of mail that stands still (`WordMailStill`, `MailStatus` and the log, in `mailwatch.go`) is worked out beside the rules, and no rule reads it.
  The two minutes until that word count from the first moment at which the session wants a page, after the last one that brought something, left nothing to read, or passed the furthest place that its reading of this mailbox had reached.
  That place outlasts a connection, since each new one reads from the confirmed place again.
  Each mailbox's id has one of its own, which also stands when the library has gone over to another mailbox and back.
  Each refusal has two minutes of its own, since the answer to another one says nothing about it, and it counts until it is answered, or until a page of this connection has gone past its number without showing the message.
  A list without an answer counts only where the mail waits for it: while the mail goes on, the word would be false.
  A wait that a page names counts as well, as long as a higher number or a gap is known.

- `attributiontext` owns the public pull-request attribution inputs that Dispatch reads.
  The webhook normalizer and that package use one parser, `internal/prtext`, which imports only the standard library and the generated `internal/contracts/keyshape` leaf so intake links no Dispatch implementation.
  The public package defines its own input type and converts it by value at the parser boundary.
  The parser version binds a body's carried inputs to the rules that read them; a reader accepts no inputs from another version.

- The order of Dispatch's subjects is held by depguard: `checks/subject-order/depguard.yml` names, for each subject, the subjects whose packages it may not import, and refuses every subject to each other folder of `internal/dispatch`, a new one too, but the folders that it excepts because they still import one.
  Each subject's rule comes with the pull request that makes its imports hold, so the file holds only rules that pass.
  The order holds in test files too, because a lower subject's test that imports a higher subject runs again at every change of the higher one.
  Each subject's test files stand under its rule, also where its other files do not yet; only the tests of the whole server, in `api/tests` and `app`, stand above every subject.
  The check reads only import lines and tolerates an import that Go cannot resolve, so it names `go_sdk` alone and sets `GOPROXY=off`.
  One target reads the files that ship, and a second reads the test files and those under the tests' build tags.
  The file ends with a list of the imports in test files that already broke the order: nothing is added to it, a move renames its entries, and the second target fails on an entry whose import is gone.
  A test-support package that writes a subject's rows and imports no subject but platform, such as `refs/refstest`, has a rule of its own, so a test of a lower subject may import it by name.
  A subject's read package, which any subject but platform and access may import, stands below every subject but those two and `graphstore`, so it has a rule of its own.
  A subject's routes stand above the use cases and below `app`, so they have one too, and every other subject's rule refuses them.
  The same file holds the wire families' rule, under which a family imports only the standard library and `dispatchwire` and never `net/http`, and lib's rules: lib imports no pgx and no `net/http`, and from the Envoy module only its own packages and what lib's note depends on outside Dispatch.
  Lib's rule also denies each Dispatch directory's own import-path prefix and allows lib's packages by longer exact lines, so it holds lib to its own packages without relying on the Envoy module's path.
  `internal/visible` may import only what this check lists, so that the rule on who may see a copy reads no store, connection or clock of its own.
  The independent evaluation, `internal/dispatch/evals/independent`, may import nothing of the Envoy module but its own package, so it shares none of the code that it evaluates.
  The file has golangci-lint read generated files, which it otherwise skips.
  `internal/dispatch/text` is a leaf: it imports no other package of the server.

  - `go_sdk` is the same Go SDK with no module source, no `//:go_work` and no caches of its own: a target that runs `go` with it sets `GOCACHE` and `GOPATH` under `TEST_TMPDIR`.
    A check that reads only import lines names it and sets `GOPROXY=off`, as `//packages/envoy/checks/subject-order` does: with `go`, each run would first unpack every module that the packages import.

- Production code imports no test support: revive's `imports-blocklist`, in the same `checks/subject-order/depguard.yml`, refuses the import in each file that its runs read, but in the folders that `exclude` names.
  It counts as test support each package whose import path holds an element that begins or ends with `test`, a new one too, and each package that `arguments` names.
  Another package that only tests, CI or seeding use is refused once `arguments` names it, so name it there.
  `exclude` names where the import may stand: test support itself, and the test, CI, seed and development programs that need it.
  Each folder that `exclude` names stands in `arguments` too, because no run reports one that is missing there: a library below such a program could else bring test support into production.
  revive matches `exclude` against a file's absolute path, so each line starts at `/packages/envoy/`: a shorter one can match a folder above the checkout and switch the rule off with no message.
  A run for each system and architecture that the release builds a program of this module for has the rule on, and so has `subject_order_windows_test`: each reads the module's non-test files that a build without a tag takes there.
  The release lists `.github/go-release-targets.json` and `.github/agent-secrets-client-targets.json` say which runs there are: `subject_order_test` is the one for Linux on amd64, and `subject_order_<system>_<architecture>_test` each other one.
  None of them reads a file that needs a build tag, such as `testhooks`: such a file may import test support.
  revive also reads no file that carries Go's generated-code line, so a generator writes no import of test support: golangci-lint 2.15.0 sets this in its own code, and the configuration cannot change it.

- Two checks refuse new dead code in Dispatch's server: `bazel test //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test`.
  Both checks read the Linux build with no tag and without the test files, so code that only a test or a file under `testhooks` uses counts as dead.
  `deadcode` reads each package of the server that a program of `_PROGRAMS` (`checks/dead-code/BUILD.bazel`) imports, and names each function there that none of those programs can reach.
  It does not find a package that none of them imports.
  It also does not find an exported method of a type whose values go into an interface, since reflection could call that method.
  It does not read the module `packages/envoy/infra`, so it also names a function that only that module calls.
  A new program that imports the server goes into that list, unless the import rule's `exclude` in `checks/subject-order/depguard.yml` names it.
  golangci-lint's `unused` reads each package of the server alone and names what the package itself never uses, such as an unexported constant, field or function.
  Both leave out generated files.
  `_PENDING` in `checks/dead-code/BUILD.bazel` lists the packages whose dead code is still on `main`: a line goes with the last finding of its package, and none is added.
  `bazel build //packages/envoy/checks/dead-code:deadcode //packages/envoy/checks/dead-code:unused` writes every finding, those of the pending packages too, to one file for each tool.

- Dispatch's API is composed from one module list, `internal/dispatch/app/modules.go`, and each route is declared by exactly one module.
  A route is a row of package `api` or an operation on Huma, which a package under `dispatchops` declares and a module binds to its handler.
  Each list that is read from the routes beside serving them, such as the published document or the words of the access log, reads the composed routes, since the rows alone leave an operation out.
  The composition refuses at start a route that two modules declare, a route with no handler and a route whose own declaration leaves its read class or its write scope undecided.
  No layer of an API route's chain that admits, hides or refuses a request chooses by the route's name: a choice made by a route's identity is a fact on its declaration, and a fact that follows from the shape of its path is derived from the path in one place.
  Two layers still choose by the path: the access log, for the query keys that its line records and the answers that name their line to a browser, and the slow-write test hook, for the write that a test armed.

- A transaction that `store.Pool` begins (`Begin`, `BeginTx`) records whether it wrote, and it hands out no connection.
  A call of its `Conn` or `LargeObjects` compiles, passes `go vet` and panics when it runs, so search a change for one, and use `store.TxStatus` or `store.ConnClosed`.
  A request's write transaction has no entry point but this type.
  Outside the store, only background work and a document room's append of a browser's updates write on a raw connection.
  The mark of a request's `Idempotency-Key` commits only with a transaction whose record holds a write.
  The mark asks PostgreSQL for the transaction's id, and it reads no lock table.
  The step of the Legion fence does not follow the record: it asks PostgreSQL whether the transaction wrote, so a transaction that keeps only a request's own books is fenced too.
  A write beside the request that must leave its key unmarked begins under `store.AsideFromRequest`, since otherwise a repeat can be told that a write landed which nobody made.
  The record comes from the texts of the statements, so no statement goes out on a connection where Postgres would run something else for its text, because of a setting or of a statement that an earlier borrower prepared: a connection that the store lent raw serves no transaction again, unless its holder gave it back as new.
  The pool refuses a text that begins or ends a transaction, and a `DO` block, whose statements it cannot read.
  The server refuses a `DATABASE_URL` that sets a query mode in which Postgres runs a part of a batch before it has parsed the rest.

- Work of a write route outside its own transactions and before its last commit, such as a call to another service or a write under `store.AsideFromRequest`, is done again by each new attempt (`writeAttempts`, `internal/dispatch/api/write_attempts.go`).
  A pull request that adds such work says why a new attempt can do it again.
  Work that goes on after the request starts through `GoDetached`, or through `core.GoReserved` where the handler reserved its place before the write.
  Both end the attempts.

- A new attempt of a write route finds what the last one left in a variable, a pointer or a context value, though Postgres rolled that attempt back.
  So a value that the handler, a commit callback or a row callback sets is made inside the attempt.
  Compare `core.AdmittedIssueClose` (`internal/dispatch/api/core/route_api_v2_issues_{key}_close+post.go`), a value of which each attempt changes its own copy.

- Every line of the log of Dispatch's server and its subcommands is one JSON object on standard error, in the form of `logging.NewCloudHandler`, so that Cloud Logging reads its severity and its message.
  That handler masks each credential whose form `internal/credentialform` lists, in every string of the line.
  Where a text also gets another form (`serverlog.NewHandler`), its credentials are masked first, since a placeholder in the middle of one would leave a rest that no mask knows.
  It cannot mask a secret that no form names, such as a password or a signing key, or a token that a cut left shorter than its form.
  So the fields that a caller writes are masked before they are cut (`accesslog.ClipShown`, and `clipCallerField` for the lines on a shared token).
  An id that tells callers apart is cut and never masked (`accesslog.ClipID`): the share that a request is charged to, whose line shows it masked, and the caller and the session of a search's record, which decide whose search it is.
  A mask would give two people whose logins hold a credential's form one text, and with it each other's searches.
  A key of a write keeps its session cut too, so a line masks the start of a credential at the end of an id of just that length.
  The code that holds a secret of no form must keep it out of its errors.
  A reader of this tree's own build takes that form alone (`dispatchlog.ServerLines`).
  A reader that can meet an older build takes the older forms too (`dispatchlog.ServerLinesEitherForm`).

- A Legion daemon's write whose epoch is below its project's fence, or that names none once the fence is above 0, is refused before the write has any effect, the raise of the fence excepted.
  A daemon's write is a request to a route of any method but `GET`, whose credential proves the daemon's own session, or proves another session's and names the daemon in `act`; the session that the credential proves stays the author.
  A write with such a borrowed credential records the session's use in `agent_sessions`, and then whose session it proves, only after the first check, each in a transaction that checks the fence, because they decide who may read the session and the rows that it writes.
  Either can wait there for another write of the session or of its person, so where the broker's earlier answer has run out by then, Dispatch asks the broker again before the handler runs, and refuses a token whose authority is no longer the one that the layers outside the check judged.
  That refusal is one of an ended credential too, so it says nothing about the caller (`core.ForgetEndedCaller`).
  The spent proof of a token, the record of the daemon's own session, and that session's use in `agent_sessions` precede the check and are stored at any epoch.
  A refusal of a layer outside that check comes first, the early part of the route's caller gate among them, and stores nothing of the write at any epoch.
  Each transaction that the store's pool opens for a daemon write other than the raise, and in which the write wrote, checks the fence again before it commits.
  The write keeps the first refusal of that check (`core.FenceRefusal`), and each writer of a refusal then answers `STALE_EPOCH` in place of its own, so code that drops the error of a refused transaction cannot hide it.
  Those writers do not see a `2xx`, so the settlement and the read of the checks that come before a close ask for that refusal, and the close ends there.
  The refusal of a credential that has ended stands (`core.ForgetEndedCaller`), and names no project and no fence.
  The record of a rate limit that GitHub answered takes the check too; outside a close, its refusal alone does not change a `2xx`.
  The key's own row, which never keeps the fence's refusal; a stored file object that no row names; statements a handler sends outside a transaction to complete a write that committed (the display trees of a text the write stored); and work on a context the write does not derive from its request are not the write's change, and the guarantee does not cover them.
  The short-card replica slot is server-owned scheduling state in `duty_holds`: its acquisition carries the card's cancellation and deadline, each with the second in which a take already sent still gets its answer, but no request values, and its renewal and release stay independent of a refused daemon write.
  The records that a card's own run writes (its request, frame, sources and end) keep their request-derived Legion fence context.

- A raise of a project's fence to a higher epoch returns only after each transaction of that project that passed its check under an older epoch has committed or rolled back; when that wait is longer than 5 s, it answers `503 FENCE_BUSY` and changes nothing.
  The options of the store package that add or remove another commit step leave the check on a daemon write's transaction.
  The check rests on READ COMMITTED, so a change that moves a daemon write to another isolation level changes the fence's step first.
  No raise to a higher epoch passes while any registry row of a build without the fence stands, live or not yet pruned, and a trigger of the database refuses such a build's registration while a fence is above 0.
  A pruned process of an earlier build whose registry connection alone failed still commits unfenced writes until it stops.

- Migration runners, and the auto-deployer's `schema_applied`, poll their session advisory key rather than waiting in a blocking statement: a waiting statement keeps a snapshot that a concurrent index build under the key may need to outlive.
  The broker uses a separate session key for non-transactional builds so an older broker can finish its transaction-key wait without holding that build behind its snapshot.
  The broker does not retry a transactional batch in place after a lock timeout: the failed transaction rolls back the earlier migrations in that batch too.
  Keep `standard_conforming_strings=on`, `backslash_quote=safe_encoding` and `client_encoding=UTF8` during migrations so PostgreSQL reads their text as the runner's scanner does.
  Otherwise backslashes can escape plain-string quotes, escaped E-string quotes can be refused, or another encoding can absorb a backslash into a multibyte character.
  PostgreSQL converts that UTF8 text to the database encoding and can refuse characters that encoding cannot hold.
  Reset `session_authorization`, `role` and `search_path` before each migration so a `SET` that an earlier migration left does not change how unqualified names resolve.
  Reset them in that order because setting `session_authorization` ends `SET ROLE` and changes the user that `"$user"` names.
  A migration's own `SET` or `set_config` can still change how its later statements resolve names.

- A migration of Dispatch lets go once a read or a save has waited 3 s for it, because the build before it serves on while it runs.
  The limit is on that wait and not on the migration's own time: most long files hold nobody up, and PostgreSQL's `transaction_timeout` would end them too, with their session.
  A file that was at work is broken off, and the release fails; a file that waited for a lock of its own steps aside and is tried again.
  The lock watch cancels only a statement that its reading before saw too, and the runner waits for a reading in flight before it goes on, so that no late cancel ends the next statement or the commit.
  Only `migrationOptions` in `cmd/dispatch` sets the limit, for `envoy-dispatch migrate`, a server that migrates at its boot and the commands that migrate; the broker's runner has none.

- A `-- replaces:` line accepts an earlier migration text but does not change the schema it made.
  An edited landed migration is safe only if every later release can read and write both resulting schemas; use a forward migration to reconcile them or reset every database that ran the earlier text.

- A merged migration may leave its store only where the store's newest baseline covers it, or where the store's entry in `internal/pgmigrate/cmd/edited-migrations` names its version, file and checksum as withdrawn.
  A database that lacks a covered migration whose file is gone is refused, and the refusal names the release to run first.
  A database that ran a withdrawn one keeps what it made and starts on a build without the file, and only the `versions` command reports a version that no file of the build has.
  The version stays taken: that database refuses another file under it, so what comes back takes a new number, and the gap in the numbers stops no start.

- With no layout step, the hub's render and Cipher's placement are the single-account ones: the render declares no account and carries no step tag, and every client but the hold census's user, the `connection-cut` login and the user `role-move-census` sits in the account `BROKER_NATS_ACCOUNT` names.

- Only three users sit in `$SYS`: the hold census's, `hold-census`, admitted only while the writer hold is held, `connection-cut`, by which the auth service lists and ends connections, and `role-move-census`.
  By `role-move-census` the tool that moves role groups asks all of today's servers who is connected, so that no move starts while an older listener runs.
  It may send that one request and no other: it can end no connection and ask no single server.
  At `native` only `connection-cut` has a place there.
  The auth service refuses `connection-cut` while the hold is held, and lets it in while the hold cannot be read: it can only end connections, and an ended session must not stay because a record is damaged.
  Outside `$SYS`, only the grants of the role service's two sign-ins, of the read service's `catchup-answer` and of fan-out name a `$SYS` subject, and only `$SYS.REQ.USER.INFO`, with which a connection asks when its own login ends (`natsgrant.LoginSubject`).

- Every grant `natsgrant` builds refuses each of the three role-lease keys its publish allow overlaps, but the held operator's own held rows on a key under a hold.
  `natsgrant.HeldAPI` does not take the rule: it keeps the denies of the grant it is given and adds none of the keys', so its held grant refuses a key only where that grant does.
  The hub's render refuses no static user over them; `envoy-infra barrier-read --role-lease-keys` refuses one that admits a key.

- No message reaches two service imports of one account.
  The server gives an account with JetStream its own import of `$JS.API.>`, so such an account imports no `$JS.API.` call but a direct get and a pull's next, which that import does not take.
  The verifier's rule `operator-import` refuses these two as well where they come from another account with JetStream.
  An account imports a service under its own name, and the render's check refuses a service import with a `to`.

- The read service signs in with one token as `catchup-store`, whose grant reads and writes the stores, and as `catchup-answer`, whose grant answers the sessions, the operator and the move tool, so the login that answers holds no right on a store.
  Where the stores stand on two sets of NATS servers, `catchup-store` signs in on both and `catchup-answer` only on the mail's.
  The login that answers, `catchup-answer`, needs a hub with one account or with the layout `native`.
  At the first hold and at the containment cut it stands in `SERVING`, which exports none of the addresses at which it answers the sessions, the operator and the move tool.
  At `native` it stands in `CLIENTS`, as the operator does, and its answers to the sessions cross as a service that `SESSION` offers.
  The hub retains the legacy `INTAKE` account and its storage imports during the cutover.
  `catchup-store` sits alone in `CATCHUP_STORE`, which imports the production storage calls derived from its grant and `$JS.API.INFO`; every call names its target store and response kind.
  The verifier judges those rows against the family table but reads only the captures the code declares, so a declared capture does not provision one.
  Only the account that holds the mailbox stream exports its stored copies' live subjects to the sessions, which stand in `CLIENTS` and at `native` in `SESSION`; `SERVING` publishes none there.
  Neither account has JetStream, and each reaches its stores only through same-name service imports from the account that holds them.
  The transfers and session-records streams sit in `JETSTREAM` at the first hold and `STORE` at containment, where `CLIENTS` imports none of their storage routes.
  At the first hold `CLIENTS`' whole JetStream imports from `JETSTREAM` reach them, as they reach every store there.
  `internal/catchup/stores` refuses a store without an identity, and the topology step gives the session-records stream its own.

- The broker's wake publisher is admitted only by an explicit `broker-wake/-/*` service entry, one per broker account.
  From the first hold on, it sits alone in `BROKER_WAKE`, with no JetStream and one same-name service import of `notifications.envoy.brokerwake.*` from `JETSTREAM`.
  The stream's publish acknowledgement returns through that service response to `_INBOX_envoy._broker_wake`, the prefix `bus.BrokerWakeInbox` shares with the sender.
  It has no stream or consumer API right and subscribes to no notification.

- Each store has one row in `natslayout`'s table, which decides its account and whether `CLIENTS` keeps today's calls of it at the containment cut.
  Every other crossing of a store into `CLIENTS` is the declaration's own, such as the listeners' and Dispatch's two reads of the records of moves and the listeners' reads of the role service's stores.
  `topology`'s table adds only the stores that have no row of their own.
  `native` gives its stores the accounts of these rows, and names one by hand only for the four numbered streams of role mail, which no other server holds.
  A bucket's keys cross into `CLIENTS` by a wildcard and never by one literal key, since an answer that a client aims at that key would cross too.

- The grants of a listener, a webhook listener, the listener beside Dispatch and Dispatch subscribe `_INBOX_envoy.listener.<machine id>.<word>.>` for the word of each store account that `natslayout` declares, and no grant holds that machine's prefix whole.
  The role service answers a listener under the same prefix, and a listener whose own projects differ from its entry has to be refused those answers.
  `natslayout` imports `natsgrant`, so each caller of these builders passes them the words.

- At the containment cut an account answers the flow control of a stream's consumers only where it may create each consumer of that stream.
  A flow-control reply can move the floors of a consumer that acknowledges by flow control, and an account that may create each consumer can already change each one.
  So `CLIENTS` imports `$JS.FC.<stream>.>` beside `$JS.API.CONSUMER.CREATE.<stream>.>` and never without it (`clientsStreamCalls`), and the verifier's rule `flow-control-export` refuses every other export of a `$JS.FC.` subject, whatever store it names.

- No account relays a service: the verifier refuses an account that exports a service subject which overlaps one of its own service imports.
  The declaration has no account mappings, and a change that adds them extends that rule, since a mapping from an exported subject onto an imported one relays too.

- At the first hold and at the containment cut no client of `CLIENTS`, a session included, publishes on catch-up's session subjects, `envoy.catchup.v1.*.session.>`.
  The verifier refuses a static user there that does, and an import of these subjects into any other account, under their own name or another.
  At `native` the sessions stand in `SESSION`, and the verifier refuses a login of `CLIENTS` that may send a session's call to the read service or the role service.
  It also refuses one that may hear such a call or send at the session's address for its answer, unless it is the login that answers the call.
  At each of the three steps it refuses every login of `CLIENTS` but the operator's that publishes on one of the operator's three calls of the read service.
  It also refuses every login there that publishes on `envoy.catchup.v1.move_end.tool.>`, by which the move tool ends the list of any session.

- At the first hold and at the containment cut no static user changes one of fan-out's two stores or 24 readers, or takes a message from a reader.
  The verifier's rule `fanout-static-user` refuses each whose publish rules, less their denies, admit one of the calls of `natsgrant.FanoutCalls`.
  It judges those direct calls alone.
  At the first hold a client of `CLIENTS` that may configure a stream in `JETSTREAM` can aim the stream's republish at a key of the two stores, or set one of the log's readers back, and one that may create a consumer there can aim its deliveries at such a key.
  A login of the auth service gets the denies of the readers from the owner of its kind (`natsgrant.ProtectedConsumers`), and no grant but those of fan-out, topology and the operator reaches a store.

- The presence bucket `envoy_presence` sits in `JETSTREAM` at the first hold and in `PRESENCE` at the containment cut, where `CLIENTS` imports of it only its key writes, the two leader reads, `$JS.API.STREAM.INFO.KV_envoy_presence` and `$JS.API.STREAM.MSG.GET.KV_envoy_presence`, and the batched direct get `$JS.API.DIRECT.GET.KV_envoy_presence`.
  No consumer call on it crosses there, since the create of a consumer under a free name could change another reader of the bucket, so `presence` lists the sessions with no consumer.
  `CATCHUP_STORE` imports its key writes, the same two leader reads, and the direct get of the read service's own record.

- The listener that the sessions of every project register at reads the holders of several roles in one answer, by the batched direct get `$JS.API.DIRECT.GET.KV_envoy_roles`, which `CLIENTS` imports from the account that holds the bucket.
  `natsgrant.Edge` lacks it, since a stream answers a direct get on any reply subject that the request names.
  `natsgrant.DispatchListener` has no need of it, since no session registers there.
  Both of these listeners read one holder at a time.

- The tool that moves a session between message paths sits alone in `MOVETOOL`, an account without JetStream that imports each call of its grant on a store (`natsgrant.SessionMove`) under its own name from the account that holds the store, and `$JS.API.INFO`, which the verifier requires there and the grant does not hold.
  Its request to the read service crosses at `native` as a stream into `CLIENTS`, where the read service answers, and the answer comes back as a service that `MOVETOOL` offers, so no answer of the server can be aimed at the tool.
  At the first hold and at the containment cut neither crosses: the read service answers no session there, so no session is on the native path.
  From the containment cut on it alone writes the records of moves, `KV_envoy_transfers`, since a record says which path serves its session.
  At the first hold and at the containment cut their key writes cross into `MOVETOOL` and into no other account, but at the first hold a client of `CLIENTS` that may configure a stream or create a consumer in `JETSTREAM` can aim its republish or its deliveries at a record's key.
  So can the role service's storage login, with the deliveries of a consumer that it creates on the role leases, which share `JETSTREAM` with the records until the containment cut.
  `native` has this account with its reads of fan-out's places and the read service's records, and not the records of moves.

- The records of moves sit in `JETSTREAM` at the first hold and in `STORE` at the containment cut, where `CLIENTS` imports of them only the listeners' and Dispatch's two leader reads (`natsgrant.TransferReads`).
  `Host` holds no subject of them, since a host's sessions share its user, so a grant takes the two reads from `Listener`, `DispatchListener` or `Dispatch` and never from `listenerGrant`.
  Those three ask on addresses under a reply prefix that `Host` cannot subscribe to, `bus.TransferReplyPrefix`, since a host hears each answer on the ordinary inbox; an edge listener asks on its own machine's inbox.
  Each such request has an address of its own and takes only the message that has that address for its subject: nats.go's shared inbox gives whatever arrives there to the request that waits, and the server delivers a stored message on any address that a consumer names, under the subject that it is stored under.
  Whoever sees such an address can still answer on it, since the answer of a direct get of any stored message has the address for its subject and the server checks no publish right for it.
  A request looks at its caller's context right before it is sent, since nats.go holds its connection's lock through a reconnect's handshake.
  A list that names fewer records than the leader counts is refused, since a session without a record counts as one that never moved.
  Catch-up may read them: the declaration refuses every other storage call of its input on them.
  NATS checks no client's right to the reply address of its request, so in one account an answer can be aimed at a record's key; from the first hold on it comes back into the client's own account, which holds no records.

- A listener serves a session only while the record of its moves permits it (`internal/sessionpath`), and it asks the bucket's leader before each act that makes or starts something: a registration, a repair, a relay's restart and a new socket.
  A heartbeat that changes nothing, an open socket and the relays' loop go by what the listener last read, which a look at all records every 20 seconds keeps up to date: a read for each would hold up every session.
  Two paths that serve one session deliver each message twice, so the record comes before what the session's token says of its path, and no answer about a token that permits the old side is kept for a later act.
  What is kept, until the record changes and for at most 24 hours, is that a token named another path, since a repair and a relay have no token to ask by.
  The listener that hears this word need not be the one that delivers, so it marks the session's registration entry (`session.SessionEntry.ElsewhereAdmission`), which every listener watches, and each of them then stops serving the session.
  A listener whose last look at the records failed cannot tell whether a record says otherwise, so it stops at its next complete look.
  The mark also outlasts a record that the listener reads and that names no change, since such a record says nothing of the path.
  The mark names the registration that it follows and counts for that one alone, so the next registration that a listener accepts ends it everywhere, also where an older build copies the field into the new entry.
  Without an answer the listener keeps what stands for the session, makes nothing new, and tells the program to try again: an outage of the records stops no delivery that runs.
  A side that is not the old one stays so until another answer is known, since the outage would else start what the listener has stopped.
  At the start of a term one look at all records answers for every session, since a read for each session at once would fill the server's queue of API calls; the look begins after the term does, because a record that is older than the term counts.
  The old consumer is deleted only where the open record permits it, after another read of the leader, and also while the registration stands.
  A listener that alone holds a session's start, since the server has no consumer from which to read it, writes it down before it lets the session go.
  A host's listener reads no record of moves: its user has no right to them, since the host's sessions share that user, and it gives no session a consumer.

- After a session's move to the new path ends, its program may ask the listener for the old path for 30 more minutes (`sessionpath.LateAfter`), and only then does it count as left behind.
  That refusal is the right answer and comes again with each try, so an alarm on the number of refusals would limit how many sessions can move at one time.
  The time runs from the moment at which the hub stored the closed record, not from the first refusal, so a listener that starts anew does not begin the 30 minutes again.
  After a way back that was refused it runs from the change to the new path, since the record of the way back has replaced the one that told the end.

- A session that comes back from the native path begins where the record of its move says, with the topics that the record names (`bus.SessionReturn`, `sessionRelays.finishReturnOnce`).
  Its consumer, the note of a deleted one, its row of topics and its known-session record each bear the number of the stay.
  One with a lower number, or with none, is of a time before the native path served the session: its place would skip mail or repeat it, and its topics would bring back one that the agent has ended.
  A listener that has missed the latest move leaves a consumer with a higher number alone, since that one serves the session now.
  A topic that only such a consumer lacks is no lost one, since the native path brought that topic's mail.
  The listener takes the record's topics over before it plans the first registration of the stay or ends a topic of the session, and once, since the agent follows and leaves topics from then on.
  The known-session record tells that they were taken over, also where the row or its number of the stay is lost since, and then no topic changes: a topic that the agent has ended would come back, and one that it has followed since would go.
  A stored row gets its number again, and a row that is gone or does not decode is left so, because an empty one in its place would say that the session follows nothing, and the listener would narrow the consumer's filter to it.
  The session's own registration is not refused for such a row, since nothing else ends the loss: it stores a row with the topics that it names and with the number of the stay.
  While the known-session record cannot be read, the listener writes no row that lacks the number, and tells the program to try again.
  A record that does not decode counts as none: the registration replaces it only after this step, so a refusal here would come again each time.
  It ends no topic either while its last answer is that another path serves the session and the record of its move cannot be read: the session can have come back since, and the topic would come back with it.
  Once a consumer of the stay stands, the listener tells the session's project that its deliveries reach it again (`listenerwire.DeliveryReady`), and it tells the session in one letter what may be missing.
  The report says since when mail may be missing, which is the earliest time that the record names.
  Where nobody knows what the session had read, the stored time of the first message that the consumer can bring counts too, and the letter names it.
  It holds the letter back while the command can still find another loss, and sends a second one only where the end of the session's list on the native path, which can come late, names a new loss.
  The record can name that loss while the session sleeps and has no consumer, so each registration compares the record with the last letter.
  The letter's identity is written down before the letter is first sent, so two listeners, or one that was cut, send the same letter, and a host shows it once.

- A session that began on the native path has no record of a move, and a request without a token of its own names no path.
  For such a request the listener looks at what the native path itself shows (`session_new_path.go`): the last entry of the session's list there, or, where the log holds none, a presence that reports mail, which only the read service writes.
  What it finds there counts like a token that names another path, and only where the record names no change, since a list can outlast the way back.
  A program often reaches the listener before it signs in on the native path, so the listener looks before it makes anything for the session and again at a heartbeat every five minutes: both paths can serve the session for that long.
  A look that had no answer spares only the next heartbeats theirs: a registration that would make or change anything looks again, and makes nothing while it still has none.
  A list that cannot be read is a side that is not known.
  A registration waits for that answer until one second of its time is left, and for at least one second, so a hub that pauses for a moment turns no new session away.
  A presence that cannot be read counts as none, because a session there has a list, and a registration would else need one more bucket to answer.

- A listener keeps no registration of a session on the native path, so for a direct message it reads the session's last list entry in the notification stream (`nativeRecipients`).
  The record of a move counts before that entry, because a move that runs or has just ended can be newer than the last list.
  Where the listener remembers that a session came back, it reads the record again first: the session can have moved once more through another listener, and a hand-off would then bring the message twice.
  The send route, the endpoint `sends_resolve`, which Dispatch asks before a send, and the shared consumer all ask this one reader.
  The routes that look a session up or list sessions (`/v1/registry/{session_id}`, `/v1/sessions`) do not ask it, and know a session that began on the native path as little as one that does not exist.
  So a Dispatch that still asks those routes (`DISPATCH_SESSION_DELIVERY=listener`) takes such a session for gone.
  A message to such a session is stored on the session's own subject and never handed to its Legion daemon: fan-out delivers what is stored, and a hand-off would bring the message a second time.
  The projects that decide who may reach the session come from the entry, and a session that the sender may not see is answered as one that does not exist.
  For that session the listener asks the same stores as for an id that nobody has, and answers "try again" wherever it would for that id.
  Without this rule, "no live session" would show that the session exists while the log or the records of moves cannot be read.
  Its presence is read only after that decision, since a further read would show the sender that the session exists.
  "Running" comes from the presence of the session at the end of its chain of handovers, because fan-out delivers there.
  A wake names that session too, since a Legion daemon finds an agent by its current session alone; where the chain cannot be read, the wake names the session that the sender wrote to.
  Where the entry cannot be read, a session that the listener knows by its record of 30 days still gets its message stored, with no hand-off, and one that it does not know is answered with "try again": "no live session" could be wrong, and the sender would give up.
  A session that moved can still have its registration from the old path; where that is marked as served elsewhere, or the last look at the record of its move says so, the shared consumer asks this reader too and holds no message for the old consumer.
  The shared consumer asks again until the message's last try and then wakes the session, also with no hand-off: a wake is harmless on either path, and a hand-off on the native path brings the message twice.
  Where the presence cannot be read, the message is stored and the session is woken, since a wake for a session that runs starts nothing; a send that asks for a running session alone is answered with "try again".
  The same holds for an old or missing presence while the read service's own record does not show that the service was running (`presence.ServiceRecord.AbsenceKnown`), since every session at work has an old presence once that service has stopped.
  The shared consumer then wakes the session at once: a wait would send back each message for each session on the native path for as long as the service is away.
  A host's listener may not read presences, since its user is that of the host's sessions, so it always answers by these rules for a presence that cannot be read.

- That last list entry also says which projects the holder of a role of the role service has, where the listener has no registration of that holder.
  The answers that can name the holder are the lookup of the role, and the answers to a send and to a claim; all of them ask one function (`holderEntry`), so that they judge a holder by the same registration or list.
  Before it asks for the list, it reads the registration from the leader of its bucket and then the record of the session's move, since the listener can remember an older state of both while the session has come back through another listener.
  Where one of these reads fails, no caller from whom a project can be hidden is told the holder.
  A list that a move back has ended counts as none, since it repeats the projects that the session had before it came back, and so does a list that cannot be read.

- The role service's stores sit in `JETSTREAM` at the first hold and in `ROLELEASES`, `ROLESUCCESSION`, `MAILBOXES` and `STORE` at the containment cut, where `CLIENTS` imports of their requests only those that a listener's entry allows (`natsgrant.RoleListenerReads`): the info of each, and the stored-message get of the two copies of the records that say who serves a role.
  The declaration makes these imports from that grant and keeps no list of its own, because a right without an import gets no answer, and a listener that cannot read who serves a role answers each call for one with "try again".
  The info of each store crosses on a hub with no role service too, so that JetStream answers that there is no such stream.
  Without that answer a listener there could not know that there is none, and every role would hear "try again".
  A listener's calls to the role service and the answers cross no account, since both sign in to `CLIENTS`.

- The search word counts the term picker reads (`search_word_counts` and `search_word_projects`, migration `20261219040000`) are kept per project, and rest on three facts.
  A row of a project is readable by exactly the readers of the project, apart from a node reserved for its author, which no kind of `search_items` takes: `internal/dispatch/access/items.go` reduces each owned row, document and message to the project test, and no access is per document.
  For each project that is not on the counts' not-filled list, the counts equal an aggregate of its `search_items` rows at every commit, since statement triggers on `search_items` keep them in the transaction of each statement that writes it, whichever build or step runs it.
  The counts follow a write when the search items worker takes it, and lag it until then: they weigh the words a check searches by, and the number of a project's items chooses how a search reads its one keyword list (`keywordListPath`), and a word that stands in enough of them gives that list's search its total (`searchTotalFilledSQL`), so no answer names or returns an item from them.
  Every writer of an item's text or `project_key` takes `lockSearchItemsQuery`, and none runs in a person's or an agent's write.
  The row security triggers of documents, comments, asks and messages, and the key fill, write an item's access columns alone, without that lock, and the counts do not change with them; the triggers do so in the write that moves the row.
  So a batch of the worker can wait for an item that such a write holds until the server's limit ends the batch, and what the worker does with the item after that passes over a row that another transaction holds.
  Statement triggers note each saved row for the one keyword list ([the store's rules](internal/dispatch/store/README.md#rolling-releases), "The notes of rows that an index still holds in its memory").
  So a change that adds an input of the filter through which the counts are read, a rule that hides a row of a project from some of its readers, or a writer of `search_items` adds in the same pull request what keeps the counts exact: for the input or the rule, a queue row for each item it changes or a live read of it by whatever reads the counts; for the writer, the lock, or a queue row for the worker instead.
  A rule that hides an item from every reader, as a deletion does, adds that item in the same pull request to the rows that `searchTotalFilledSQL` takes off the counts, since a search's total rests on them.
  `TestEachItemClausePassesAProjectRowByItsProjectAlone` (`internal/dispatch/access`) fails an item clause that tests a row of a project by anything but its project.
  A change that admits a visibility that splits a project's readers for a node kind that a meaning graph or the word counts hold keeps such rows out of them in the same pull request.
  Until it does, `api.Register` refuses to start the server and names each index, node kind and visibility that splits a project's readers (`IndexesSplittingReaders`, `internal/dispatch/api/core/requestkit/split_readers.go`).

- With `DISPATCH_MEANING_VECTOR_ARMS` on and the `meaning_vectors` fill done, the meaning arms of a search, of the related-item check and of its cross-project leg read only the rows of `meaning_vectors` of the projects that their reader may read (`meaningVectorReadProjects`), and walk only graphs of one project and one kind (`store.MeaningGraphKinds`), so a row the reader may not read changes no meaning result.
  The default partition holds the vectors of several projects, each private project's among them: no arm walks it, and each exact read of it names the project keys.
  This rests on the fact that the word counts rest on: a row of a project is readable by exactly the readers of the project.
  A search at a past time walks no graph, whatever the setting or its header says: it compares every embedded text, because a walk can miss one.
  It compares issues, asks and messages first by the half-precision vectors in the rows of `meaning_vectors` (`search_texts_copied`), each text by the copy under its own project.

- With the arms off, or before that fill is done, they send the statements of `internal/dispatch/api/search/searchkit/search_meaning_before_arms.go`, which walk `embeddings_cosine_issue`, `embeddings_cosine_ask_part` and `embeddings_cosine_message_block`, or read a small project's vectors exactly through `embeddings_kind_project`.
  Each graph holds every project's vectors of its kind, so on a walk a row the reader may not read is never returned or counted, and can still change which readable items a search finds by meaning.
  So with the arms on, a process that cannot read the fill's record does not fall back to those statements: a search of the present answers without its meaning half, marked, the related-item check answers by keywords, and the cross-project leg is dropped.

- Each Dispatch process runs the filtered meaning work of one search at a time (`filtered` in the API's `meaningSlots`), because such a search spends up to 1 s on documents and 4 s on comments while it holds a meaning slot and its helpers' connections, so a few of them at once would hold every slot.
  A search tries once to take the place, without waiting, and one that is refused walks its slices within their share of its time left, marked `filter_budget`.
  The lists of issues, asks and messages that a filter keeps take no place, because the walk and the full read that they stand before take none: a list within its bound replaces both, and one past its bound adds only the list, which reads no vector if its items pass the bound, and stops one vector past it if only their vectors do.
  It gives the place back only once every helper has given back its connection, so the place bounds the search's work in the process and not in the database, where a cancelled helper's backend can run its statement until PostgreSQL finds the closed socket.

- Lock the rows of `embeddings` in the order of `kind` and `id` before a statement writes several of them, as `lockVectors` in [`internal/dispatch/embedqueue/store.go`](internal/dispatch/embedqueue/store.go) does.
  A writer of windows takes the owner's search upkeep slot before these rows, because the embedder does.

- Every database login can read the names, bounds and constraints of all tables, and those of a partition of `meaning_vectors` hold its project's key.
  So a project that is private, or whose latest privacy preparation is not cancelled, has no partition, and its vectors stand in the default partition.
  The pass that makes the partitions moves such a project's vectors out to the default partition, and back into a partition once the project may have one.
  Both ways go in steps that commit on their own, and a later pass goes on from the step where one stopped, also after a switch halfway.
  After 5 s on one project a pass looks after the others, in both directions.
  Do not let it stop for the build of a graph: until that build ended, a half-moved private project would keep its key in names, and the moved vectors of a half-moved public one would stay out of reach.
  A walk through a project's vectors passes over those that a writer holds, and the next walk takes them.
  A walk that moved nothing ends the project's turn if more vectors are left than the last step may take: any at all on the way out, and more than a batch on the way back, where the attach takes the rest.
  A later pass goes on.
  Without that rule the walks would follow each other for as long as the writer holds the vectors, and the pass would not end.
  During a move out, a read of `meaning_vectors` finds only the vectors that have moved; during a move back, it finds only those that have not, until the partition is attached with all of them.

- Each step that makes a name with the project's key holds the project's owner lock (`LockOwner`) from its question whether the project is hidden to its commit, because a switch takes that lock too: once `MeaningVectorNamesHoldKey` answers no for a private project, no later step may make one.
  A move back takes the lock on the default partition only for its last few vectors and the attach, which reads the default partition once.
  A step that needs an exclusive lock on the partition or the default partition first locks both `in share update exclusive mode`, before any advisory lock and with a `lock_timeout` above `deadlock_timeout`, so that PostgreSQL cancels a routine autovacuum there.
  Only then does it take its advisory locks and ask for the exclusive lock within 500 ms.
  Keep that order, although advisory locks come first elsewhere: every write of the project waits for its owner lock, and none waits for a lock in that mode, which conflicts with a vacuum and with no write.
  The two steps that make a name, the one that makes the table and the attach, take the project's owner lock among them; the detach and the drop of the graphs take none.
  Under that lock the attach moves at most one batch, and with more left it goes back to the batches.
  It counts what is left between that first lock and the owner lock, so that a large project gets its table without waiting and no writer waits for the count.
  Do not count earlier: the count's own lock on the default partition stays until the step commits, and the step would then wait for another server's attach while that one waits for it.
  The statement that moves them counts again under the lock, and moves none if more than a batch is left, because a writer can have committed vectors during the wait.
  Look for the project's vectors in the order of the primary key: the table's statistics are from before the batches, so without `order by` the planner can read the vectors of every other project in the default partition before it finds the few that are left, while the project's writers wait.
  The drop of an emptied partition has the longer limit itself instead, because autovacuum cleans the partition's TOAST table on its own, `lock table` cannot reach that table, and nobody else waits for a detached one.
  An autovacuum against wraparound is not cancelled, nor is the build of a graph: the step gives up, and a later pass goes on from there.
  So the key of a project made private while its graph is built stands in names until that build ends.
  While a release rolls out, a server of a release without this rule can make the partition again; the next pass of a newer server takes it away.

- While a vector stands in a detached partition, the triggers that delete or clear its copy, and the repair of its owner, do not reach it.
  So each move compares the vectors with their sources and queues an owner repair where the source or the owner's place in the project is gone.
  On the way out a batch does so for the vectors that it moves, and on the way back the comparison follows the attach.
  A batch out also leaves out a vector whose source is gone or has no vector, because no writer can change that while the batch holds the owner's key.
  Let it leave out a vector for no other reason: a move of an issue to another project and the deletion of a comment take no owner key, so the batch moves those vectors and queues the repair of their owner.
  It first tries the owners' keys, exclusively, and compares in a later statement, because a statement that did both would compare with a snapshot from before the keys.
  On the way out the vectors of an owner whose key a writer holds stay for the next walk: the batch would wait for the copy that the writer has written, while the writer can wait for the key of another owner that the batch holds.
  Every writer of a source takes the owner's key first, and a batch of the owner repair tries it too, so a batch out and a repair leave each other's owner for a later turn.
  On the way back the batches take no owner key and pass over only the rows that another transaction has locked; a repair that waits for such a batch gives way after 100 ms and tries again.
  After the attach nothing moves any more, so the comparison queues each owner whose key it does not get.
  Do not queue every owner that moves: the repair job takes `MeaningVectorOwnerRepairBatch` owners a minute, oldest first, so a large project would hold up the repairs of all others.
  The table `<partition>_unchecked` keeps the place of the comparison on the way back, from the attach to its end, so a stop does not lose it.
  The last step of an attach queues each owner that it moves under its lock, because a delete planned before the attach can miss the moved copy; those are at most the few vectors that were left.

- Postgres ends a session of Dispatch that sits idle in a transaction for 15 seconds (`internal/dispatch/store/idle_transaction.go`), so a process that freezes or loses its link lets go of its locks.
  A transaction that waits for longer work outside Postgres first gives that work a limit of its own, and lets its session sit idle for 15 seconds more than that limit: its lock never goes free while the work that it protects still runs.
  One exception is the close of a deleted document's room: once begun, it runs to its end and may outlive the document's lock, and it closes only the room that it took.
  Another is a write that computes the edits of a document, which no limit ends: a second after it began its edits, its session may sit idle for 75 seconds, and if the session still ends first, nothing is stored, because the edits run on a copy.
  The operator's commands that read in transactions of their own have no limit on their work either: their session may sit idle for 5 minutes and 15 seconds, and holds no lock that a write waits for.
  A lock that a session holds outside a transaction has no such limit.
  A `worker` process that takes the events outbox from a process whose hold lapsed first ends the other's sessions that wait for their client inside a transaction begun before the lapse.
  The take itself can still wait for the 15-second limit if the other process froze between its lock of the hold's own row, which a write under the hold takes last (`lockPublisherHold`, `internal/dispatch/outbox/role_expiry.go`), and the commit.

- Each session of a Dispatch server process ends its `application_name` with the process's identity, a random UUID (`store.WithIdentity`), and the events outbox's hold names its holder by it.
  A take-over cannot find a session that hides the identity (a name set by hand, a connection opened outside `store.Pool`), so name one through `Pool.SessionName`.
  Some maintenance sessions keep an exact name for other processes to compare: a step of the search index compaction, the write-out of a keyword index, an index build's session, the HNSW freeze's session during each `VACUUM` and the meaning vector prewarm pass's reading transactions (in `internal/dispatch/store`: `search_index_compaction.go`, `index_builds.go`, `background_give_way.go` and `maintenance_identity.go`).
  If such a process freezes inside a transaction, only the session's idle limit of 15 seconds ends it.
  None of them locks a row that the outbox needs, so the first batch does not wait for them.

- When a process takes a lapsed hold, it finds the replaced holder's transactions in the same database and under the same login, and ends only the sessions that wait for their client inside a transaction begun before the lapse (`internal/dispatch/outbox/replaced_sessions.go`).
  A process that froze inside a transaction keeps its locks, and the first batch would wait on them.
  The client can owe a statement (`wait_event_type` is `Client`, or `pg_stat_activity.state` is `idle in transaction` or `idle in transaction (aborted)` and the backend waits for nothing) or have stopped reading an answer (an `active` statement whose `wait_event_type` is `Client`, such as `ClientWrite`); every other session, such as an index build or a VACUUM at work or a statement that waits for a lock, counts as at work and goes on.
  The state tells an idle transaction for the moment that its backend wakes to handle a signal, such as those that another session's `DROP DATABASE` or catalog changes send, since its `wait_event_type` is empty then.
  `pg_stat_activity` reads `state` from a copy that it takes once in the look's statement, and the wait event live as it reads each row, so a backend whose copy says idle but which already waits for something else, such as a lock or a sleep, counts as at work.
  A backend whose copy says idle in a transaction is ended if it starts a statement after that copy, also one that its client sent before it froze, and is busy with no wait when the look reads its row.
  A freed lock can pass to another transaction of the frozen process, so the ending waits until each ended backend is gone, pauses for 50 milliseconds and looks again.
  After its last ending it looks again only while one of that process's transactions is at work, and at most 10 times, which takes about half a second: a transaction that got a freed lock usually waits for its client again by then, and an index build would hold up the first batch for nothing.
  The database's clock gives both times (`duty_holds.expires_at` and `pg_stat_activity.xact_start`), and a process that froze as the holder began all of its open transactions before the lapse.
  A process that lost its hold without freezing can lose a transaction from before the lapse if it waits for its client at that moment, or if its backend, idle in a transaction in the look's copy, starts a statement and is busy with no wait when the look reads its row, and that operation then fails.
  It keeps each transaction that it began after the lapse, even in a session that it opened before.
  A transaction that only holds a lock for work outside Postgres learns of that loss from its rollback alone, so such a caller returns the rollback's error and the work is done again (`writeUnderHeadLock`, `internal/dispatch/cireconcile/pass.go`).
  The statement that ends them also requires this take's own live row in `duty_holds`, so a process that has lost the hold ends nothing.
  `pg_terminate_backend` only sends a signal, so the ending waits until those backends are gone.
  All looks share 2 seconds, less than a frozen session's 15, and a failure costs neither the hold nor the batch: the process logs it, publishes, and tries once more beside its first batch.
  A statement still at work at the last look can keep its locks, and the idle limit above applies once it ends and its transaction waits for the client.
  A turn that ends before that second try is done leaves the ending to the same process's next turn, unless it ended because NATS was lost, after which the process tries no hold until NATS answers, or the process finds in between that another one has the hold: the replaced process can have had the hold since.
  A process knows only the holder that it replaced itself: when A freezes, and B takes the hold and freezes before it ends A's sessions, C ends B's sessions alone, and A's locks go free only when the limits above end its transactions.

- Each Go client of the hub that ships connects through `internal/bus`, `natsconn.Connect` or `natsdial.Connect`, never through `nats.Connect`.
  The one exception is `envoy-infra topology`, which keeps hold of the socket to end a wait for its admission, so it gives `nats.Connect` a `natsconn.ClientDialer` of its own.
  nats.go sets no deadline until the TLS handshake of a `wss://` connection has ended, so a server that never answers it would hold the client, and the connection's lock, without end.
  It also leaves a connection open when its TLS handshake, its WebSocket upgrade or, on a reconnect, its login failed, and dials the next one beside it.
  So each client of the first two has a dialer of its own (`natsconn.ClientDialer`), which closes what its last dial left: nats.go dials only when the client has no connection in use.
  `natsdial`, by which `nativeclient` and so the delivery probe's session on the native path connect, needs no such dialer: it closes the socket of its last dial itself, and the end of the caller's context ends a handshake that is open.
  A client made from the options of another, as `probe` in `natscred/service.go` makes one, connects through `natsconn.Connect` too, because two clients with one such dialer would close each other's connection.
  `natsconn.Connect` leaves a `nats://` server to nats.go's own dialer, so there a connection whose login was refused on a reconnect stays open until Go collects memory.

- A document block's text at a version is read only through the view `document_block_history`, and in a released server only the block index (`internal/dispatch/refs/block_indexing.go`) writes its table, `document_block_texts`.
  That writer names the plain view `document_block_text_store`, with the text in `kept_text`, and never the table, since the table takes that name and that column in a later release while servers of this one still save.
  The table keeps every past text whole, and its bound comes in a later release, which stores an old text as a range of its version's Markdown and redefines the view in the same migration.
  A server that asks the view reads each text right on both sides of that migration; one that asks the table takes a block with such a text for removed.
  That release computes `text` from the version, so a read takes it only for a row it gives, ranks or compares: `present` says whether the block stood, `text_sha256` compares two texts, and `opening` is a text's first 300 characters.
  The view has `security_invoker`, so its caller needs the right to the table, and a row policy there judges the caller.

- The server writes the block index of a document in batches, each a commit of its own under the owner's lock (`runBlockPass` in `internal/dispatch/docs/block_index_pass.go`), so between two of them the rows of the document are of two versions.
  The last batch alone writes the blocks of the types that the issue tree lists (`refs.IssueTreeBlockTypes`) with their links, the position of a block that only moved, the references of the document, and the version at which the index stands (`document_block_versions`).
  A reader that takes only those blocks, as coverage and the lists of the tree do, sees the index of one version and asks nothing first.
  A reader that needs every row, as the Plan list does, asks first whether the index stands at the newest version.
  A type whose blocks a reader takes for a complete list belongs in `refs.IssueTreeBlockTypes`.
  A batch commits only while the block schema that its pass began to read under is still served; after an install the document stays owed, and the next pass writes again each block that the new schema spells otherwise.
  A write that would hold the owner's lock for much of an index leaves the blocks of its version to the pass (`indexPart` in `internal/dispatch/docs/reference_excerpts.go`).
  An upload and a settlement do so where the version holds over 2,000 blocks, and where its index takes over 4,000 rows and links, as when a large document loses most of its blocks.
  An edit does so where an index of over 2,000 blocks is still owed, where its own changes take over 500 rows and links, and where it gives over 5,000 stored blocks another number; else the blocks that it adds can be named at once.
  The pass leaves gaps between the numbers, so the next edit moves no block, unless an edit deletes the old first block while the pass runs: the numbers then rise without gaps, and the next insertion at the top leaves the index again.
  Such a write notifies `dispatch_block_index_owed` in its transaction, so the pass starts at the commit; the tick every 30 seconds finds what a lost notice left.
  While the index stands behind the newest version, coverage, an issue's decisions, an approval request's answer and the issue tree name the document in `index_owed`, a reference's target carries `index_owed` beside its name, and a recorded result counts for a check only by the words of the stored version.
  The pass that completes such an index appends `references.published`, also where it has no link to publish, and an open page then reads those answers again.

- The server writes the search windows of a document in batches too, by rules of their own (`writeSourceWindows` in `internal/dispatch/docs/window_source.go`).
  Each batch writes or deletes at most 2,000 windows in a commit of its own under the owner's lock, and every write comes before the first delete, so a search between two batches still finds the text that stands.
  The document stays owed its windows (`windows_owed_at` in its `document_block_versions` row) until the last batch.
  No batch looks again at what an earlier one wrote, so each one also writes that row, and a pass that finds the row written by another one stops and leaves the document owed.

- A bullet or ordered list keeps its row of the block index where only its marker changed (`HoldsBlockText` in `internal/dispatch/refs/blocks.go`), since the renderer alternates the markers of lists that follow one another, so one new list changes those of every list below it.
  So the stored `text_sha256` of a list can be the sum of its text with the other marker, and a reader that finds a block by that sum compares through `HoldsBlockText` or `FirstMarkerSum`.

- Compaction folds the stored edits of a document that are more than 2 minutes old into one row, but no further than the end of the newest version: the last stored edit before the first one after the version's place (`artifact_versions.doc_update_version`) that changed the text (`doc_updates.content_changed`).
  The edits up to that end give the text of the version with the block ids that came after its place, so a pass can index the version while somebody types on (`readVersionDocument` in `internal/dispatch/docs/version_document.go`).
  Compaction keeps that end until a newer version stands, or until the first edit after it is 15 minutes old (`compactMaxTailAge`), which bounds the stored edits of a document that gets no version.
  `foldPointSQL` and `checkCompaction` read that point from one piece of SQL (`heldEditSQL`): with two different points the queue would try a document, fold nothing and forget it.

- A service on the hub serves only while `bus.HubGate` passes the build of the server each of its connections is on against `natsversion`'s hub rule, which names the nats-server builds that carry the fix of nats-server's `LoadLastSeq` fault and the services it checks ahead of a minimum.
  The role service asks about each connection that it makes, and no reconnect follows, because none is made again in place.
  The read service asks its gate before it takes a list, before it answers for a session's mail and before it compares the lists.
  The renewal of the lists asks no gate, since a list that is not renewed for 72 hours is gone.
  A heartbeat's presence asks none either: the service writes and removes it on no condition, so the fault cannot touch it.
  The service's own record, which it writes on a condition, needs none.
  If the hub wrongly answers that there is none, the service counts anew, and absences are unknown for 300 seconds; if the hub refuses the write, the record gets older and the alert `envoy_catchup_away` fires.
  nats.go keeps no `git_commit`, so the bus's dialer keeps the first INFO line of every socket it dials, and a connection the bus did not dial cannot be checked.
  The rule lives in `natsversion`, a root package, so the daemon's module can read it too.

- One value stamps nats-server's `gitCommit` in every Go binary and test that links the nats-server `go.mod` names: `NATS_SERVER_GIT_COMMIT` in `bazel/go/nats_server_stamp.bzl`, which Bazel's build of the server takes through `//patches:nats-server-stamp.patch` and a build outside Bazel through `scripts/nats-server-stamp.sh`.
  The stamp check requires all three module files to name a replacement whose commit starts with that value, or all three to omit the replacement and require the stock release whose commit starts with it.
  The value moves with the linked source in the same pull request, and `internal/testnats`'s `testnats_bazel_test` holds the server every `//bazel/nats` service runs to that commit and release.
  A hooked build of `scripts/forced-order.sh` links a patched copy of the server and takes no stamp.
  `scripts/nats-server-stamp.sh` prints, one a line, the go flags of the stamp rule: `-buildvcs=false`, and an `-ldflags` whose `-X` sets nats-server's `gitCommit` to `NATS_SERVER_GIT_COMMIT`.
  nats-server's `init()` puts the first seven characters of the build's `vcs.revision` in `gitCommit` wherever the build records one, which in a checkout is the checkout's own commit, so a stamped build records none.
  A build or test takes the script's output as arguments, as in `go build $(scripts/nats-server-stamp.sh) -o natsd ./internal/testnats/cmd/natsd` and `go test $(scripts/nats-server-stamp.sh) -run '^TestTheRuleStampsTheModuleBuiltServers$' ./internal/testnats/`.
  The script's arguments are more linker flags for its `-ldflags`, since go keeps only the last `-ldflags` it is given; with arguments that line holds spaces, so read the lines into an array and pass the array: `mapfile -t stamp < <(scripts/nats-server-stamp.sh -s -w)`, then `CGO_ENABLED=0 go build "${stamp[@]}" -o natsd ./internal/testnats/cmd/natsd`.
  Every script and workflow that runs `go build` or `go test` outside Bazel on a package that links `github.com/nats-io/nats-server/v2/server` passes its flags, whether or not a test there reads the stamp, and `cmdtest`'s builds take them too.
  A missing value file, or one with no single `NATS_SERVER_GIT_COMMIT = "<hex commit>"` line, makes it exit 1 and print a flag that go refuses, so a build that takes its output as arguments stops rather than running unstamped.

- Compact issue-tree cursors (`SourceArtifact` and `BranchDigest` in `internal/dispatch/api/issues/issue_tree_branch.go`) follow a reader-first rollout: a release that reads compact checkpoints deploys to every serving process before a later release mints them, so a token handed across two builds during a roll neither replays from an empty order key nor fails branch verification.
  A cursor binds no membership snapshot across builds: a continuation served by a preceding build uses its listing and can omit ordinary documents newly included by a later build.
  Each build preserves its own complete membership, ordering and same-build continuation.

- Dispatch's agent stream history route passes a session's page to the browser as the session wrote it, once `agentstream.ValidHistoryPage` holds.
  That check reads only the page's version, kind, session, frames and earlier cursor, and lets every other member through, so a piece of a picture in the conversation (`image`, with the cursor of the next piece) reaches the live view unchanged.
  `TestAnImagePieceIsAHistoryPageTheRelayPasses` fails if the check starts to refuse such a piece.

- Each writer of Dispatch's `deploys` table keeps the pair's `current` row of `deploys` in the same transaction, under the deploy writer lock of that repository and program (`lockDeployProgram` in `internal/dispatch/delivery`), and clears the old row before it marks the new one, since `deploys_current_pair` allows one current row to a pair: the deploys routes with an Apply receipt (`RecordReceiptDeploy`) and without one (`RecordDeploy`), and the delivery reconciler (`RecordProductionDeploys`).
  `linearhistory.ShipLinearly`, which makes the deploys of a test's or a benchmark's repository, inserts them first and marks the newest of each pair in a second transaction (`SwitchDeployPointer`).
  A receipt is stored in the receipt columns of its own `deploys` row, and `deploys_receipt_key` holds one row to each durable key.
  Until an operator runs `envoy-dispatch deploy-pointer switch`, every read of current takes the greatest `(deployed_at, id)` of a pair and receipts are refused; the switch, the row of `release_pass_receipts` under the pass `deploy-pointer-switch` that names the build that threw it, turns on reads of `deploys.current` and receipts together, for every server at once.
  Each read of current tests the switch as a one-time condition of its statement, so PostgreSQL runs only the branch it selects: the list of a repository (`currentDeploysOfRepository`) reads `deploys_current_pair` after the switch and the `distinct on` of today's read before it, where a test of the switch inside a per-row `case` would cost one lookup for each stored row.
  A writer that finds a pair with rows and no current row marks the pair's greatest `(deployed_at, id)` current before it compares its own row; only a server of the release before this one, writing after the switch, leaves a pair so.
  The read from before the switch (`latestDeployOfPair` in `currentDeployOfPair`, and the `distinct on` branch of `currentDeploysOfRepository`) goes in the first release after every deployment of Dispatch has run the switch, since only that read is right on a database whose switch has not run.

## Delegated credentials

- The answers to a sign-in and to an introspection name the token's rights in one object, `authority`: its scope, its projects, its owner, its binding and who stands behind it.
  A session cannot introspect its own token, and it needs the object to send to a role.
  A session's subject for a role send holds a digest of it, and only the auth service knows all of it, so a client that guessed a part would publish on a subject that the hub does not grant.
  A program that is too old for its session's stored path gets no send at all.
  One function writes both answers (`oauthwire.Authority`) from the claims that the token was minted with, and the hub's grant is computed from the introspection, so the two cannot differ for one token.
  A reader refuses a member that it does not know, because a digest over a part of the object is another digest; so a member added later, and sent to every client, leaves every session of an older client without a send to a role.
  `member` is therefore sent only to a client that asks for it in the token request (`envoy_member=true`), and the rights and the context id of every other token are without it.
  Its word, `full` or `limited`, is what the broker found about the person when it gave the token, and a sign-in at the hub takes it as it stands.
  The word ends with its token: when that expires, or as soon as Dispatch tells the broker that the person became a restricted member, whether the token names them or is held for them.
  A machine that writes with the key that a person, or a person's machine, enrolled for the session has the word of that person, though its token does not name them.
  A broker that has neither Dispatch to ask nor a Workspace domain to go by (`BROKER_PROJECT_ACCESS_URL`, `BROKER_SIGNIN_DOMAIN`) gives no word to a token of a person or of such a machine, so its session counts as limited.
  So a machine that writes with a person's enrolled key acts on the word of its trade until its token ends.
  It ends when Dispatch tells the broker that the person became a restricted member, else when it expires, `BROKER_ACCESS_TOKEN_SECONDS` after that trade (540 seconds by default).
  `on_behalf_of` is personal data, and no log line that is written from an `authority` holds its text.

- A login that a machine gets by itself names no private project, neither when it is made nor at a renewal (`sharedLogin` in `internal/cipher/oauth/exchange.go`).
  Such a login is a person's machine login or the pod of a person, where the token acts as the person.
  Its trade keeps each project that it names, that is public and that its person sees (`projectaccess.PublicNow`), since a message from a restricted member reaches only an agent whose token names the project of the message.
  It drops every other project and refuses none, since the machine cannot know which of its projects turned private.
  The answer comes from Dispatch at that trade and never from a remembered or kept one.
  A project that Dispatch gives no answer about is dropped too, with one warning in the log for the trade, so the login works on while Dispatch is away and its next trade names the project again.
  Each trade decides this anew and its token comes without a refresh token, so no project is carried past `BROKER_ACCESS_TOKEN_SECONDS`.
  The trade's answer, and no other one, has `issued_projects` and `projects`, the projects that the trade named and those that its token names, so that a client can tell.
  The introspection of the token does not say what was dropped: a service reads a project there as one that the token had and lost.
  The machine login of a restricted member has to name one project, so there the rule is that the project is public (`projectaccess.VisiblePublic`), by an answer that Dispatch gives at that trade and never by a kept one.
  A project that turns private ends each token that names it, as every loss of access does, and the next trade gives a full member's login a token without the project and a restricted member's login none.
  Where that loss is counted after Dispatch's answer and before the token is stored, the trade is refused `temporarily_unavailable` (`HoldAccess`), and the next one asks Dispatch again.
  A sign-in that the person confirmed by hand keeps its projects, and so does a token whose projects an operator's entry lists: a Legion daemon and the pods of its agents.
  A broker that has no Dispatch to ask still refuses each of these logins that names a project.

- The secrets broker keeps verified pod-account evidence with each permanent session-to-registrar binding: the account and the URL of the issuer whose token verified it.
  Registration release ends the pod's own exchanges, not its registrar's authority to delegate for that session.
  Issuance checks the current account policy, that the account's entry names the stored issuer by the pod exchange's own rule (`identity.PodProvider.IssuerNamed`), the subject person's Dispatch hold and project visibility, and the entry's fixed session before its token-storage transaction.
  That transaction locks the permanent registration, refuses an account or issuer that changed meanwhile, and takes the ordinary claim on the subject's session name.

- The `oidc` identity provider (`internal/cipher/identity/oidcissuer`) takes the workload tokens of the OIDC issuers that `BROKER_OIDC_ISSUERS` lists.
  A workload's account is `oidc:<issuer name>:<account claim value>`, and its instance stands where a pod's uid stands: its registrar registers each session for an instance, bound to the key that the session proves.
  The exchange mints a workload's token only under such a registration, and only where the registration verified the trade's own account, the issuer of its token and a key.
  A registration that moves a session, from one instance to another or between a pod and a workload, takes the session name's binding first, so the writes of one session take turns.
  A lower generation than another instance's live one refuses it (`409 GENERATION_SUPERSEDED`); otherwise it releases the other instances' registrations and ends every token that one of them admitted, with an `ended_rights` row of cause `session_moved`, in its own transaction (`oauthstore.Store.RegisterPodSession`).
  A trade locks its registration `for share`, so a move waits for an open trade and then ends its token.
  Dispatch refuses an instance's token while no session move assigns the session to that instance (`CheckBrokerSessionAssignment`).

- `internal/ciphertoken` interprets the distinct delegated token shape and requires each service to opt in.
  Dispatch owns its route, body and project restrictions; the listener owns its direct-send restriction.
  A service that does not understand the shape refuses it rather than treating it as an ordinary session credential.

- Cipher gives its configured listener account effective project access only when introspection also asks for `envoy_projects=current`.
  The answer keeps the verified identity in `issued_projects`, uses `projects` for authorization, and reports the oldest original Dispatch check among all issued projects, including refused ones, in `projects_checked_at`.
  A live Dispatch answer takes priority; a stored or remembered refusal removes a project only if its question time is more than one minute after the token's stored request time, since request setup, second rounding and broker clocks can obscure their order.
  An earlier refusal retains the project without a usable check time, so mail waits; a retained allow keeps its original time.
  Stored reads share 250 milliseconds inside the one-second mail budget before live reads, with at most four readers in each phase; every key still checks this broker's remembered verdict after that bound, while an unread answer with none remains uncertain.
  A missing-project answer whose write failed invalidates older saved answers for everybody in this broker until a missing answer asked at the same time or later is stored, or the broker restarts.
  A newer live answer still wins; once this broker knows the project exists again, another person's older saved answer is uncertain, never restored.
  The current 30-second per-person cache is checked first; a failed missing write does not evict another person's cached answer.
  Only a token with no issued project or no person gets the present time without a Dispatch project check.
  Readers without the option keep the issued-project answer, so Cipher and listeners can roll independently before private switching is enabled.

- Dispatch's existing actor record keeps the subject session as author and the acting daemon in `act`.
  Ownership and reviewer readers credit the subject, not the daemon.

- The auth service refuses a session's login when the session's name is longer than the broker enrols (`exchange.MaxSessionBytes`), because the hub writes a client's authenticated name whole in its log, and a reader of that log needs a limit on the length of a line.
  It checks the length alone: a name that the broker would refuse today for its characters keeps its login.
  The limit holds for the names in a hub's log once every auth service that answers the hub has the check and each connection that an older one admitted has ended.

- The secrets broker alone knows by which path a session takes its mail, `legacy` or `native` (`internal/cipher/sessionpath`): it stores the path, tells it to the session's program in the token answer, and gives the session's login at the hub the rights of the stored one.
  Where it cannot read the path, or a later release stored a word that it does not know, it refuses the login and tells the program to try again, and never takes the session for one on `legacy`.
  It gives the same answer to a session on `native` whose token names no authority that it can read, and to one that the hub's layout step places in `CLIENTS`.
  No setting changes a stored path; only the operator's or the move tool's request does, and each change is recorded.
  Each stored path has a random id, its link, and a move names the link that it read at its start: a request that names another one is late and changes nothing, so the operator, who can give a path a new link, needs no record of a move to end it.
  A host behind a listener's relay never signs in at the hub, so a listener can tell the broker that it is about to serve such a session, and the broker then stores the old path for one that has none and that the hub would let in on it.
  It does so too where the hub refuses the session's token only because its entry leaves the hub out: nobody but the listener serves that session.
  A listener says so with each registration, each heartbeat and each relay socket that it opens, and with no other request.
  Only an answer to a question that said so lets it serve such a request: one that it keeps from another request can say that no path is stored, and the hub can let the session in on the new path meanwhile.
  It says so with the one question that it asks for the request in any case, and so before it has checked the request's proof and topics.
  A registration that it then refuses can have stored the old path, which loses no mail, since the session's next token names that path.
  A listener whose account may not say so serves by the stored path alone, which a session without one does not have.
  A session's login ends at most ten minutes after the hub's own time of its request, and the hub asks before the path is read, so a change can say from when on no login judged by the path before it is left.
  The end of every login, a service's too, is the hub's time plus the span that the auth service counts, never a time of the auth service's own clock, since the hub's clock ends the login.

- A session on `native` has one list of projects at a time (`internal/cipher/sessionlist`), since its mail is copied by that list: with two at once, one program would get mail that it may not see.
  The hub's login alone stores the list, in the statement that also decides between two first logins; a token request compares and tells.
  Another list gets in once the last login by the first one is over, or sooner once a look has found no connection of the session: a refused login asks for one, and each named server has to say two times that it holds none.
  While there are servers where no look asks ([Two sets of servers](infra/docs/nats-hub.md#two-sets-of-servers)), it always waits for that end.
  A finished look only permits.
  The login that brings the other list uses it up in its own statement, where the look's stamp has to be that of the row it has locked.
  The database gives the row another stamp at each login by the first list, so one at an auth process of an older release counts too, and so does one that changes neither the list's id nor its end.
  A look ends no connection and has no time limit: a silent server leaves the wait for the first list's end as it is.

- `projectaccess.ClassifyMember` is the one place that decides whether a person is a full or a limited member, from Dispatch's answer about them.
  The broker joins the question and the decision in one function (`projectaccess.Members`), which the token exchange asks for the word `member`.
  `none` is a full member's only for an address on a configured Workspace domain, and a missing or unknown answer is an error, never a kind.
  A broker that has no Dispatch to ask takes everybody for `none`, so the address decides alone, and such a broker without a Workspace domain gives a person's token no word.
  Where Dispatch was asked and gave no answer, the address does not answer in its place.
  Each copy of the broker that gives out tokens needs the same `BROKER_PROJECT_ACCESS_URL` and the same domains (`BROKER_SIGNIN_DOMAIN` and `BROKER_SIGNIN_WORKSPACE_DOMAINS`), since each writes the word.
  A copy without that URL goes by the address alone, so it gives `full` to a colleague whom Dispatch restricts, and gives it again after Dispatch's message.
  `projectaccess.Restricted` asks another question, whether Dispatch restricts the person, and there `none` is no restriction for any address.
  The token exchange asks that one too, where it decides which token the person may have.
  The text of an error of either question can hold the person's address, so the error of a refused trade, and that of an enrollment refused for a kind that the broker does not know, hold the fixed words of `projectaccess.UnreadKindError` in its place.

- The secrets broker uses Dispatch's answer about a person before it has stored it (`projectaccess`, `keepPerson`) only where the answer takes nothing away: a full member, not held, whose answer the hold gate accepts by its deadline.
  The gate and this decision ask one function, `NotHeldDeadline`, so an answer that the gate refuses is always stored first: one that has passed its deadline, or one without a deadline where `BROKER_HOLD_REQUIRES_DEADLINE` is on.
  So a sign-in of a person whose rights stand waits for no write, also when many programs sign in at the same time.
  Every other answer is stored first, because another copy of the broker, or this one after a restart, serves a person by the stored answer while Dispatch cannot be asked, and must not give back what Dispatch has refused.
  A late write has the same time limit as each other write, and its failure leaves the same marks.
  Two late writes run at a time, and only a fixed number of answers wait to be stored; past that number an answer is stored first again, so a database that hangs takes neither all the connections nor the memory.
  The stored rows compare the times that Dispatch gave its answers, so a late write never replaces a newer answer.

- A loss of access at Dispatch also ends the rights that the secrets broker gave: when a person leaves a project, when a person becomes a limited member, and when a project turns private.
  The transaction that takes the access away at Dispatch writes a row for the loss beside it (`access_losses`), so no loss commits without one.
  A worker of Dispatch (`internal/dispatch/access/lossnotes`) tells the broker of each row and deletes it only once the broker has said yes, so none is lost while the broker is away.
  The broker ends the tokens and the stored grants that the loss names.
  A release that commits more than five seconds after the start of its check is checked again first (`requests.CheckLife`), and a request through the airlock that leaves more than four seconds after its own (`lastLookAfter`).
  It also turns each kept answer that shows the lost project (`project_standing`), and the one that there is no such project, into one that hides it, so nobody sees the project by it while Dispatch is away.
  An answer that shows a project, or that there is no such project, is stored only while the losses of the person and of the project are as many as before the question, so one that a loss overtook does not show the project again.
  Of a yes that a loss overtook, the broker stores only that the project exists and whether it was public, so an older answer that there is no such project, or that it is public, does not count again.
  An answer in the memory of a copy of the broker counts for 30 seconds.
  Within them, one that lets somebody in counts only while the losses of its person and of its project are as many as before its question (`basis.takes` in `internal/cipher/projectaccess`), and otherwise the copy asks Dispatch again.
  So a release, a request and the decision on it, a list, an airlock's connection, a check of the model judge and an enrolment go by no answer from before a loss, also in a copy that was not told of it.
  One that refuses stands for its 30 seconds, and a copy that cannot read the counts asks Dispatch.
  A request reads the counts of all its people and projects in one statement (`projectaccess.Expect`).
  A decision that rests on several answers reads them once more at its verdict (`projectaccess.Settle`), since a loss can come while it waits for a later answer, and is made anew where one has moved.
  A list judges all its rows by the counts from its start.
  The page of a request is one decision with everything that it shows, since nothing but its request's own time ends it.
  A list stops asking Dispatch 3 seconds after it has read its rows, and reads the stored answers for one second more, all rows together.
  The sign-in at the hub compares no counts for the kind of its person, since it takes the word `member` of the token, and the loss that limits a person has ended the token that the person signs in with.
  A token that has ended keeps its row until it expires, since a loss finds by the row whose connections have to go.
  A person who becomes a limited member also ends the tokens of machines that are held for them (`oauthwire.Claims.HeldFor`), but one who loses a project does not, since a machine has its projects by the operator's entry.
  It knows a loss by its id, so one that is told again ends nothing.
  It keeps each for 40 days, since a Dispatch that is restored from a backup has forgotten it.

- The secrets broker tells Dispatch of each login that names projects, public ones too, after it has committed the login and before it answers the trade (`projectaccess.Logins`).
  A trade that is refused is thus told to nobody, and the claim on the session's name has already refused one that would put another person on somebody's agent.
  The login goes out whatever Dispatch answers, since a broker that refused it would stop every agent whenever Dispatch is away.
  The first login that Dispatch does not take waits a second at most, and while one is behind, the later ones do not wait.
  Every 2 seconds the next of those that are behind is told, in turn, and the others right after it once Dispatch answers.
  One that has waited for an hour when its turn comes is given up.
  A broker that restarts has forgotten them, and tells Dispatch of each at the login's next renewal, which comes before the login ends.
  A login that names no project is not told: no project hides its agent, and a row that names none would show an agent that Dispatch does not know.

- The secrets broker counts the losses of each person and of each project (`internal/cipher/accesscount`), so that no answer of Dispatch from before a loss gives a token after it.
  A trade reads the counts of the people and the projects that it asks Dispatch about.
  The transaction that stores its token compares those of the token's person, of the person it is held for and of its projects.
  Where one has gone up, it stores nothing and has the caller ask again.
  It does not compare the person of the entry of the machine that a sign-in acts through: what that entry admits ends after five minutes in any case.
  It compares no two times: they would come from the clocks of two machines, and an answer can be on its way for any time that its caller waits.
  A loss takes a lock for each of its names alone, and the trades of a name share it, so a loss finds each token that was stored before it, and a trade that comes after it finds the count.
  Both take these locks in the order of their keys and before those of the tokens, and the tokens in the order of their signatures, so none waits for another in a circle.
  They are advisory locks: PostgreSQL lets a new share lock of a row join those that stand, past a writer that waits, so the trades of a busy project could keep its loss out for ever.
  A check of a token asks neither Dispatch nor the counts, so it goes on while Dispatch is away.

- Requests that make or end a login at the secrets broker take the locks that they need in one order: the row of the person's sign-in, the lock of the key (`oauthstore.LockKey`), the row of the login, and then the tokens in the order of their signatures.
  So two of them at the same moment never wait for each other in a circle.
  Where the login comes from a pod or a Google account, the lock of that pod or account goes before all of these (`serviceends.Admit`).
  One path goes the other way: a read trade of a sign-in locks its login and then the key that its token is bound to.
  That makes no circle, because this key is never the login's own: the exchange refuses a `DPoP-Holder` proof by the key that proves the sign-in.

- The sign-ins at the hub that wait at the same moment write their paths and lists in one transaction (`logindb.Writes`), so a wave after a restart of the hub waits for the disk once for each batch, not once or twice for each session.
  They wait as the reads below do (`logindb.Together`), for one batch at a time.
  None is answered before that commit, and none waits for others to come: one that finds no batch under way goes out at once.
  A batch that fails says nothing about the sign-ins in it, so each of them then writes alone.
  A batch locks its rows in the order of table and session, and the clean-ups skip locked rows.
  A new statement that locks several of these rows in one transaction has to do one of the two, or it can end in a deadlock with a batch.

- A sign-in asks for its path and its list only in one of the 64 places for decisions, and for 200 ms a question (`logindb.Ask`).
  Its write waits for the shared commit outside of them (`logindb.Wait`), as one of at most 1,024, so a disk that stands still holds up neither a service nor a session that writes nothing.
  That wait may take what is left of the decision's 1.5 s, less the 200 ms of a list that is still to come and 100 ms for the answer, and never less than a question may.
  Past the bound a write waits in its place, and for no longer than a question.
  A new question about either has to go through `logindb.Ask`, or one that hangs keeps a place for the whole decision.

- The tables by which the auth service decides a login (`internal/cipher/logindb`: the writer hold, the sessions' paths, their lists of projects, the key of the connections' labels and the ended records) stand in a database that a stack can name apart from the broker's, with a list of migrations of their own.
  Six more tables stand with them, and nothing uses them yet: `login_database` holds an id that tells one database from another, `login_contacts` is for the addresses at which a copy of the login has asked the broker, and the row of `old_path` is for the time at which the old mail path ends for every session.
  `signin_list_positions` is for how far the login has applied the list of ends that a sign-in service signs, and `signin_list_ends` is for each record that such a list has ended.
  `signin_list_seen` is for each position that such a list has named and that the login has not applied yet, so that the login finds out when the service's database went back behind one of them.
  All of them leave the broker with the login in a later release, so no statement reads a table of both databases, and each use of them takes its connection from the login's database.
  The broker hands out secrets and tokens while that database is away; a login that needs it is refused, and never decided without it.
  The login's own pools (`logindb.OpenPool`) run with `enable_seqscan = off`: PostgreSQL can keep a plan from the time when a table was nearly empty, and would then read all of it at each login once it is full.
  So every statement on them needs a fitting index, since without one PostgreSQL still reads the whole table and gives no error.
  The reads of a token, of who holds its session's name and of a person's hold and kind run on the broker's main pool, so each turns full reads off for its own statement (`oauthstore.ReadByKey`).
  So does the read of a token's path in a copy that serves no hub, which has no pool of the login's own.
  The deletes of the login's expired rows keep no plan, for the same reason.

- These ends take the connections with them within 10 seconds, where a stack names its hub's servers (`BROKER_NATS_SERVER_NAMES`, and `BROKER_NATIVE_NATS_SERVER_NAMES` for a second set): a session's path that changes or gets a new link, a pod and an account that the operator ends, a token that ends with a loss of access, a token, a credential or a person's sign-in that is revoked, a machine login that a new one replaces included, and the tokens of the instances that a session's move left.
  A connection on servers where no look asks ([Two sets of servers](infra/docs/nats-hub.md#two-sets-of-servers)) stays until its login ends, 15 minutes at most.
  A registration that is released leaves its connections until their logins end, unless a move of its session ends its tokens.
  The transaction that ends a record writes a row that names it (`internal/cipher/ends`), and each auth process looks every 2 seconds for open rows.
  A token and a credential get their row from the next look, since they stand in the broker's own database and the rows in the login's.
  The transaction that ends them leaves their names beside them, those of a loss in `access_losses` and those of a revoked right in `ended_rights`, so a broker that serves no hub can end a right too.
  The look forgets a name only after it has written the row.
  It writes the revoked rights first, the newest before the older ones, in portions that each stay written, for a quarter of a second at most, and then the losses, so neither holds up the other.
  A portion is locked until its rows stand, so two processes write different rights.
  The broker's database ends that lock once it hears nothing from the process for two seconds, so a process that freezes holds its portion back from no other.
  A credential's one name stands for all its tokens, and it also finds the connection of a token that had ended before.
  A sign-in has no name of its own: each of its tokens carries the sign-in's credential, which ends in the same transaction.
  The access token that a login's renewal replaces leaves no name, since no connection was made with it and the login goes on.
  A look finds a row's connections by its record, since the hub shows each connection's records as labels.
  It takes each connection of a session or a service without a label too, since nothing tells whose that is.
  A path's row also names the session: a path can have had several links, and a move has ended it only once the connections by each of them are gone.
  Its age counts from the first look that finds it, which is after the commit, and never from its write: a transaction can commit long after it wrote, and a sign-in can be let in between the two.
  The row that a look writes for a token or a credential counts as found at once: that end was committed before the look read its name, so no later sign-in reads the right as good.
  So these rows never wait among the ends that no look has found, and a backlog of them holds up no end that an operator stores.
  It is finished only once every named server has said that it holds none, and by no time, so a server that is silent is told of and never taken for an empty one.
  Two sets of servers are asked at the same time in one look, so one that is away holds up no cut on the other, and a row is finished only where both have answered for it.
  While there are servers where no look asks, those answers finish nothing, and the row is finished 16 minutes after its find.
  Each end is a row of its own, also of a record whose last row is open, since a connection can begin between the two.
  No two processes share the work out: both look and both cut, so one that stops delays nothing.

- An open call through the broker's airlock also ends within ten seconds of a loss of access: a stream, a WebSocket, a tunnel or a plain forward.
  The proxy (`internal/cipher/proxy`) looks at the grant of each open call every 4 seconds (`watchInterval`) and gives each look 3 seconds (`watchReadBound`).
  No look waits for an earlier one, so one that hangs hides no end from the next.
  The first look that counts for a call comes 4 seconds after the call's own check at the latest, so what a request waits before it leaves adds nothing to the ten seconds.
  A look goes by no answer from before a loss, so no message about the loss has to reach the process that carries the call.
  A person on hold keeps an open call for up to about 40 seconds: Dispatch sends no note of a hold yet, so a look goes by an answer of up to 30 seconds ago.
  With such a note, a hold will end the call within ten seconds too.
  A look that fails ends no call, so a failover of the database cuts none.
  A call whose grant could not be read for ten minutes ends (`lostContact`), since nobody can say any longer whether it may go on.

- The operator's end of a pod or of a Google account is stored twice, and each half has one owner.
  `internal/cipher/store/serviceends` has the broker's half, in the broker's database: each HTTP route that takes a platform token asks it, and so does each read of a token of the broker.
  `internal/cipher/ends` has the login's half, in the login's database: the sign-in at the hub asks it, and its row has the connections cut.
  One store alone would tie the two together: in the login's database, each HTTP request would fail while that one is away, and in the broker's, each sign-in of a service at the hub would.
  `POST /v1/nats/ends` tries both writes, the broker's first, each with a time limit of its own.
  It checks its caller and stores the end over a connection beside the broker's pool (`Store.Aside`), since requests of the ended one can hold each connection of the pool.
  No other route uses that connection, so nothing stands in front of an end.
  No transaction spans both and no queue brings a missing half: the call answers 503 and says what is not confirmed, and the operator sends it again.
  Where the broker cuts no connection, nobody reads the login's half, so the call stores the broker's alone and answers 409.

- The broker's half takes with it what the ended pod or account was given: its machine logins with their tokens, and each enrollment of the pod or each session that the account's logins enrolled.
  The end is stored first, and waits for no lock that a request can hold: the ended one can keep its own row busy, and a renewal that waits for that row has the lock of the end already.
  From then on a new request of the ended one is refused right after it has asked, and holds the lock of the end no longer than that.
  So what follows waits only for requests that were let in before, and for whoever else holds one of the rows: a pod that an ended account started can keep the row of its login busy.
  An account's end is stored twice in a row: a session that is let in beside the first time can look younger than that, and is older than the second.
  Each request of an enrollment asks for the end too (`enroll.EndTakes`): where its key is checked, and again after the lock under which it gets a grant or a secret.
  What passed that last question just before the end can still be answered: a secret is released at most 5 seconds after the checks began, and no grant made so to a pod lives on once the call for its end has answered 200.
  An enrollment and a registration of a pane or of a pod ask again right before they commit (`serviceends.RefuseEnded`), since what they store goes on without who stored it.
  A call through the airlock goes by a password alone, so the read of its grant asks for the end as well: at the start of each call, and at each look at an open one.
  A session of an account is asked about by when it was enrolled, since the time of its login moves on with each new token.
  The clean-up begins with what waits for nobody (`cutOff`): it lets the lease of each enrollment run out (`LeaseCut`), except where somebody holds its row, and deletes the airlock passwords of its grants, since a session that enrolls again takes its grants over with them.
  The ended one gets nothing more, and its open calls close, even where nothing is ever cleaned up: where the process dies right after the commit, or the clean-up waits for a row, runs out of time and is never sent again.
  One limit stays: an open call ends at a look that could read, so where the process that carries it gets no connection from its own pool, it goes on until the first look that does, for ten minutes at most (`lostContact`).
  The sweep of lapsed leases ends the enrollments whose leases the clean-up cut.
  One whose row stays held all that time keeps its lease until the call is sent again or the lease runs out, since no renewal is let in after the end.

- The enrollments that an end takes at the broker follow in transactions of 25, from a list that is read right after the end has committed.
  They wait for no lock of the end, so that one request that was let in keeps none of the others alive.
  Then the call waits for that lock, and with it for each request that was let in, reads the list again and ends what is new in it the same way: a new enrollment can have taken over grants with their airlock passwords.
  A transaction that runs out of time ends none of its own, so each is small enough to finish on a slow database, and the next call gets further.
  Before each of them, `cutOff` runs once more for its enrollments and waits for the rows that it passed over.
  At most four of them run side by side and never on more than half the pool (`endedAtATime`), since each enrollment takes several trips to the database.
  The logins come last, in one transaction, which sends the same few statements for any number of them, since no index finds the access tokens of one login.
  The routes refuse them from the first commit on, so somebody who holds one of them keeps no session alive.
  One call goes on with that for 2 seconds after the end has committed (`endingLimit`), so that its caller soon hears what is left.
  Where the time runs out or a transaction fails, the call answers 503, and the same call again ends what is left.
  A pod's enrollments end for ever, since the pod does, and from the first commit on they hand no grant and no request to the next pod of their session or claim (`ofEndedPod`).
  That pod only learns what a person withheld from the session, so that it gets none of it without asking again.
  An account's sessions end as if their leases had run out, since the account goes on with newer tokens: the same session, enrolled again, gets back what it held.
  The airlock's passwords of its grants do not come back: the end deletes them, also those of a session that was dormant before, since a password opens its grant without any token.
  A token says in its stored request where it comes from (`oauthstore.Origin`): the pod, the account with the second in which Google made its token, or a word for an authority that no end can name, such as a person's sign-in.
  Each read of a token puts that beside the stored ends, so an end writes to no token that hangs on no login.
  Each write of a new right from a pod or an account shares an advisory lock with the others, before every other lock, and then asks for the end.
  The end takes that lock alone once it is stored, so a right is there by then and ends with it, or is refused.

- A sign-in at the hub asks whether the operator has ended its pod or its account, a service's by its own token and a session's by where its token comes from, and is refused where that cannot be read.
  The operator and `connection-cut` are let in then: an end that cannot be read would otherwise keep the connections of the ended ones.
  Such a login lasts one minute at most, so that the next sign-in asks again: the row that ended the pod can be finished by then, and finds no connection that came later.
  Sign-ins that ask at the same moment share one read (`logindb.Together`), and so do those that read the writer hold, since each of these reads has few connections and a crowd of services would run out of its time in the wait for one.
  None takes the answer of a read that began before it asked: the pod can have ended since.
  The HTTP routes of the operator and of the move tool ask the same beside the broker's half, and answer 503 where one of the two cannot be read.
  A broker pod that is known to have ended gets no login by `connection-cut` either, and another process cuts the one that it has.
  A pod ends for ever, since Kubernetes goes on giving it new tokens, and a Google account up to a time; a Kubernetes account does not end, since its good pods would stay out with the bad one.
  An AWS role ends up to a time too, although its good tasks stay out until each has a newer token: a role's token names no task, so there is nothing smaller to end.

- `internal/cipher/closer` finds the hub's connections of a record that has ended, by the labels that the auth service gave them, and has their servers end them.
  Each set of servers has a closer of its own, since no server of one set passes a question on to the other.
  By the same lists it tells which servers hold a connection of a session, for a look that ends none: there each connection counts that signed in as the session, whatever its labels and its age, and a late answer counts as any other.
  It knows no cause and no database, so it can leave the broker with the login.
  It holds a connection of its own to each server that the stack names, since the servers share one address and a broken link between two of them would hide a connection from a question asked over one alone.
  Over one connection it can already ask and cut at each server that the connection's own server reaches, so its tries for the missing ones may grow rare.
  Without any it makes one try and waits 2 seconds, so that an ended connection is gone within 10 seconds once the hub takes sign-ins again.
  A hub that refuses it then gets few tries.
  A connection's age comes from its own server and is held against the time since the end was found, so no two clocks have to agree.
  An end is finished only when each named server has given its whole list, asked for at least 5 seconds after the find, and none of them holds a connection of the record; the 5 seconds have to stay longer than the hub's `auth_timeout`, within which a login judged before the end gets its labels.

- The auth service writes one line to its log for each sign-in that it answered (`internal/cipher/signinlog`), so that two programs that judge the same sign-ins can be compared by their logs.
  The line has hashes of the rights and of the labels, without what the signature adds and without the ids that the login's database gives, since a program that only judges neither signs nor stores.
  The hash of the rights has the key of the labels: a session's rights hold a plain hash of its projects and its person, so without a key a reader of the log could try out whom and what they name.

## Group members

- The secrets broker reads each group's members from Google Workspace (`groups.Reader`), and every admission check reads that reader.
  Beside it, the caller `group-sync`, whose one power is `setsGroups`, may tell the broker every group's members at once, at `PUT /v1/groups`, and the broker keeps that set in its database (`groups.Directory`, tables `group_members_head` and `group_member_lists`).
  Each process loads the set at start, follows every process's write on the `broker_group_members` channel (`Directory.Listen`) and exports its age (`broker_group_members_age_seconds`).
  No admission check reads the stored set yet, so a write changes nobody's access.
  A set read no later than the one the broker holds is refused, so no write takes the store back to an older read.

## Token facts

- The secrets broker keeps for good what each session's access tokens were issued for: the session, the person, the service, the person a machine's token is held for, the project scope and the projects.
  While a token has a row, that row says it, ended or not; `oauth_token_facts` says it once the row is deleted.
  So a reader reads both token tables and `oauth_token_facts`, in one statement.
  Triggers of the database keep the facts, not the broker's code, because a cascade and a broker of the release before delete rows too.
  They run with the rights of their owner, the broker's own login since it runs the migrations, so a role that may only delete tokens keeps their facts as well.

- A deletion whose facts cannot be kept fails, and its caller gets the error from the commit.
  So the sweep stands still and writes its failure line, and a login that a newer one replaces stays.
  A revoke and a logout delete no token: they end it, and its row stays until the sweep.
  No row fails the triggers by its content or its size, since one such row would stop the sweep for good.
  A token of no session leaves nothing, and a claim that its row does not hold is kept as null, which is not the empty text or list of a token that named none.
  Each fact is stored whole under a digest of its set, and each index on a session's name is a hash index: a btree entry holds about 2,700 bytes, and nothing bounds a token's person or service.

- The triggers on a deletion run as its transaction commits, and each first takes the one advisory lock they share.
  It is the last lock a deleting transaction waits for, so two that delete tokens of the same sessions in opposite order cannot deadlock.
  A migration that deletes tokens runs `set constraints all immediate` after it: PostgreSQL refuses to alter a table with a trigger pending, and the broker applies its pending migrations in one transaction.
  The broker changes a token's stored request only to write its mail path and programs; that keeps the token's facts at once, not at the commit, and takes the lock then.

- `sessions_before_token_facts` holds the sessions the broker knew when it began to keep facts, since a token of theirs can be gone without one.
  Its sources are the tables that had a column for a session's name when the migration ran, and the three token tables, whose stored request holds one.
  A pane session names each machine that held the name, where the registrar's row keeps only the first.
  An enrollment of a release before `carry_principal` names its account by its operator, its subject or its runtime id.
  A request names the account of the enrollment that made it, unless that enrollment names another session: a request can name any session in its body.
  A pod session and an actor's binding name no account, so they only say that the broker knew the session.
  Every trade binds the session it names before it commits, so a session that had a token in the last 90 days is among them, whichever kind of token or grant it got.
  It keeps every principal that a source named for the session: a binding goes 90 days after the session's last token, and it keeps only the last of two paired accounts that held the name.
  `envoy-broker old-sessions` counts them.

## Decisions

- Dispatch decides which tasks are ready, who holds each attempt and which evidence counts.
  The daemon reconciles those decisions, and the Envoy listener moves events to the right session.

- Of the listener pods that share a machine id, only the delivery lease holder delivers from the machine's durable, relays the session consumers and runs the holder-only loops.
  Each receive term ends at its lease validity deadline, even while a bucket call is unanswered, and handles only that term's messages.
  A term replies through the client's current connection; after it ends, it takes no new message but keeps its in-hand message alive and answers it once.
  A receiver follows connection changes independently of reconnect hooks, whose earlier slow calls can delay later hooks.
  A reconnect run continues past a hook's error and reports its errors together; a retry for the same connection event runs only hooks that have not succeeded, and a connection that ends stops that run.
  The listener's own durable always keeps its fixed name, and no write or subscription of it waits for the sessions' cutover marker.
  Fixed session consumer calls still wait for that marker and refuse a converted store, and a start with fixed session names waits for it before it receives.
  A host's listener and one with `ENVOY_NO_SESSION_CONSUMER_GRANT=true` read no marker, and a read that the NATS grant refuses means that there is none.
  Interest-row reads can use a replacement connection before its watch succeeds, but those reads never fill the watch's cache under its earlier epoch.
  After a pre-lease build leaves an unbound durable under its policy, the holder proves a new subscription before moving the durable to it.
  A reconnect is judged before policy correction, so the old build cannot regain delivery after that judgment through its automatically restored subscription.
  The holder refreshes the merge-state records of subscribed pull requests when its term starts, and any pod that accepted a delivery before its merge-state store opened refreshes them once after opening, whether active or standby.
  A listener without a lease, including an edge listener, runs as its machine id's only pod.

- `agent-secrets` runs one command with the secrets in its environment, never the shell's.
  For a secret behind the broker's airlock, the command gets a placeholder and a proxy that puts the real credential only into requests its rules allow, so the session never holds the value.

- Broker replicas reserve a protected Google account in their shared PostgreSQL database before minting.
  The reservation holds no database connection across the secret-store read or the upstream mint.
  The committed grant-use record and Google's token expiry are written in the same transaction before the broker releases the token.

- For a secret of the type `tailscale-federation`, the broker releases a Tailscale access token.
  The stored value is `{"client_id": "<client id>"}`, the client id of a Tailscale federated identity, and holds no credential.
  `BROKER_TAILSCALE_TOKEN_FILE` names the projected Kubernetes token of the broker's pod.
  For each release the broker reads that file and trades the token at Tailscale once, with no second attempt.
  `BROKER_TAILSCALE_FEDERATION_SECRET` binds the one stored secret of the type to the one client id it may name.
  The broker compares both before it reads the file, so another secret with the same client id mints nothing.
  The two settings are set together; while both are unset, the broker refuses each such release.
  The release is the bare access token, and a profile whose source is such a secret, with no `proxy`, hands it over under the profile's own name.
  A values answer carries two times: `expires_at` is the end of the grant, and `value_expires_at` names when each minted value stops working.
  An Envoy release with this type changes no secret and no profile of a deployment, so no production requester gets another value until the deployment adds such a secret and a profile of it.

- An ask write, a review and a handoff on its own route take an ask block unrefused, where a comment, a message or a broadcast with one is refused `DECISION_BLOCK_IN_BODY` (`BlockBoundError`, `internal/dispatch/api/core/server.go`).
  An ask already reaches a person, so a block in its words is ugly and not silent, and refusing a person's answer would stop them from answering.
  A review's reason can answer an open approval request, so it is taken as an answer's text is.

## Build and deploy

- `docker/Dockerfile` builds the Envoy image with the servers, the read service, fan-out, `agent-secrets`, `envoy-probe`, `envoy-admin`, `event-jobs`, `envoy-audit-reader`, the merge bot's fault proxy (`envoy-merge-bot-fault-proxy`, for a rehearsal in a scratch repository) and the web app.
  The conflict worker, webhook intake receiver and proof collector have separate images.
  `.github/workflows/release-envoy-listener.yaml` publishes the Envoy image and those three images from main.
  For `event-jobs merge-proofs-source-check`, confirm separately that the excluded repository exists and is private before treating a GitHub refusal as evidence of credential scope.

- Dispatch's server has two builds.
  The production build passes no Go tag: it refuses each setting of the end-to-end tests by name, and holds no test hook route.
  `dispatchd-test`, the same command built with `-tags testhooks`, takes those settings and serves the hooks; the tests, the browser suite and the acceptance image (`dispatchd-test` stage of `docker/Dockerfile`) start it.
  A hook's code stands in files under the tag.
  Where production code calls a hook, a twin file (`*nohooks*.go`) holds the same function, which answers as if no test had set the hook.
  The twin's build constraint excludes each tag that builds the hook: `//go:build !testhooks`, or `!testhooks && !envoy_observation_test` where the listener's observation binaries take the hook too (`internal/session/move_heard_nohooks.go`).
  No twin holds a decision of production, such as a default or a refusal: that code stands in a file which both builds compile, so the tests, which all build with the tag, run it.

- `deploy/README.md` runs the image under Docker Compose and holds the listener's settings and operations; `infra/README.md` deploys it with Pulumi.

- A restore of the role bucket `envoy_roles` runs `envoy-listener raise-holder-epochs` after the restore and before any listener serves the restored store, so no epoch answered before the restore is answered again.

## Where to start

- `cmd/listener/main.go`.

- `cmd/dispatch/main.go`, `internal/dispatch/app/compose.go` and `internal/dispatch/api/routes_table.go`.

- `infra/README.md`.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this module:

- `envoy.md`: Envoy, with the packages no child note claims; `envoy-listener.md`, `envoy-role-service.md`, `envoy-read-service.md`, `envoy-fanout.md`, `envoy-intake.md`, `envoy-eventline.md` and `contracts.md` describe the listener, the role service, the read service, fan-out, the webhook intake receiver, the event lines and their query files, and the contracts.

- [`envoy-infra.md`](../../.dispatch/architecture/envoy-infra.md) describes the Pulumi components and `envoy-infra` command, which have their own [architecture guide](infra/ARCHITECTURE.md).

- `dispatch-server.md`: the Dispatch server; each note whose `parent` chain leads to it describes one part of the server.
