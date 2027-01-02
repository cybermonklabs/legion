# Dispatch web app architecture

The React app in which a person works Dispatch: the Inbox, issues, documents and agents.
Its requests go to the Dispatch server, which serves its build (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server"); every record it shows is the server's.
`AGENTS.md` says how to work in it, and `README.md` has the commands.

## Parts

- Each page or surface is a feature of its own, and every record it shows is the server's; a page may show a pending change before the server answers, and takes it back on a refusal.
  What every page shares, the requests, the query cache, the live socket that says what changed and the controls, sits outside the features, so a page adds no transport or control of its own (Modules).

- `e2e/` is the Playwright suite, which runs against a real Dispatch server and its fakes.
  The stubbed layer (`e2e/stub/`) runs without that server and answers browser requests from the shared fake in `e2e/fake/` or from recorded traffic; `bun run ui` serves the same fake to a page in the Vite development server (`UI.md`).
  By default, `linux-sandbox` passes through the machine's `/etc/hosts` and `/etc/resolv.conf` without including their contents in the test's cache key, so machines with different copies can share a cached result.
  With `--nosandbox_default_allow_network`, `linux-sandbox` gives actions without `requires-network` only loopback, so they cannot reach external nameservers listed in `/etc/resolv.conf`.

- API types come from `@legion/contracts`, generated from the server's Go route table.
  Browser runtime helpers and Going constants come from schema-free contracts subpaths rather than the schema barrels.
  The browser does not load Zod or configure its schema compiler.
  The editor is `@legion/proof-editor`, whose live edits reach the server's document room over Hocuspocus.

- Markdown tables in live and earlier document versions draw inside a scroll box owned by the proof editor's table node view.
  Text that needs to wrap contributes at most 24 em to a column's minimum width, and header controls add their width separately.
  Short columns keep their natural width.
  Wrapping columns use the remaining pane width.
  The table scrolls sideways in its box when its minimum widths exceed that space.
  The node views supply slots for the shared search field, column filters, chips and pager.
  A table of more than 50 rows opens on its first page: the node view marks the frame and a style rule hides the later source rows, so that page needs no row model.
  A writer can show all rows to edit them, and that choice lasts until Read by page or a page reload.
  A writer's caret, selection or edit that reaches a hidden row shows all rows the same way, and so does any reader's jump to a mark or block in one.
  Read by page moves a writer's selection out of the rows that the first page hides.
  The authenticated app keeps each table's view in memory across editor remounts.
  The first press on Sort or Search and filter loads its row model.
  With a sort, a search, a filter or a page the reader chose shown, the editor keeps the source rows in document order, refuses local changes to the table and draws the shown rows in a separate body.
  A cut or a writer's copy goes to the editor unless such a table is in the selection.
  A copy of a whole table gives its matching rows in the order shown.

- The edits a browser saved of a document and cannot send are kept until the person discards them: no page deletes such a row.
  A row is kept when its document is gone (the by-id text read answers `404 ARTIFACT_TEXT_NOT_FOUND`, or `404 ARTIFACT_NOT_FOUND` from a server of a build before that code) or deleted (`410 ARTIFACT_DELETED`), when it was stamped below the document's count of deletes, and when it parks on a writable restore.
  `features/kept-edits/` shows them, by artifact id, at `/unsent-edits`, which the Inbox's line, a document's connection dot and a document address's not-found branch open.
  Each row records the signed-in login and shows only to it; a row with no login, as an older build's tab writes, shows to whoever is signed in.
  The Inbox's line reads the store through `@legion/proof-editor/pending-store`, which loads no Yjs.

## Modules

Each concern goes through one module (paths under `web/src/`):

- Requests: `api/client.ts`, which holds deadlines, idempotency keys, headers and the refusal body.

- Lists that come in pages: `api/whole-list.ts`, which reads every page and gives one complete array, for a priority's issues, a document's issue query, the priorities and a project's documents.
  A concurrent change can shift offset pages, so neighbouring pages overlap by one row.
  The reader accepts a walk only if that row is the same on both pages and if every page's total is the number of rows it holds.
  After a full last page it reads one page more, because a route can count its rows in another statement than the one that lists them.
  A walk that fails a check starts again, and after three walks the read of a priority list fails, since a partial list would look complete.
  Those checks miss three combinations of changes within one walk.
  When a row moves from a later page to an earlier one while another leaves and a third joins, the walk lacks the row that moved and holds the one that left.
  When a row joins among the rows already read while another of them leaves, the walk lacks the one that joined and holds the one that left.
  When the row that two pages share moves down while another leaves and a third joins, the walk lacks a row that did not change.
  A project's documents come oldest first, so none of them moves and a new one comes last.
  Their walk therefore counts when it holds as many rows as its first page's total, so that documents an agent adds during it never make it start again.
  After three walks that deletions disturbed, the read of the documents gives its last walk instead of failing, since the read that the last deletion's event brings corrects the page.
  A person can move a priority, and its route has no other order to ask for, so a walk of the priorities that took more than one page counts only when the next walk gives the same rows in the same order.
  When only that second reading is missing after three walks, a fourth walk gives it, so one change alone never makes the read fail.
  All paged reads of a priority's issues and of the documents' issue queries in a tab share four page slots, which bounds what one tab asks of the server.
  Each read of another list has four of its own, so that reads which get no answer hold up no later one.

- A project's done issues: `api/done-issues.ts`, which `features/project/done-issues-data.ts` reads in one of two ways.
  In the view's own order, newest close first with no narrowing but a Closed window, the server pages, and each row brings the facts of its plan.
  In any other order, and with any other filter, the browser sorts and filters one whole list, and reads the facts by key for the rows of the table's page, because the whole list has no facts and a project can have thousands of done issues.
  The page asks for the newer values of the route only while one build serves (`readDeployment`), its own or another, since a server of the build before refuses them; until then it lists the whole and leaves the facts empty.
  After a rollback the one build that serves can be such a server: its first refusal stands until a reload, because each further try would take the rows away while it waits.
  `GET /api/v2/issues` answers a project that the reader lost with an empty list, as it answers a project with no done issue.
  So the view believes an empty answer only after a read of the projects that started later still lists the project, and shows that it loads until then.
  The tab that is not open holds its count of 0 back by the same rule.

- Priority issue lists: `api/issue-pages.ts` reads the list of one named priority in pages, for the query cache and table actions, because one request for the whole list takes longer as the priority grows and a page does not.
  It also compares the status and the rank of the row that two pages share, so that a shared row that moved down cannot hide a row that did not change.
  An issue that itself moves or joins while another leaves, within one walk, can still be missing from that walk, and the one that left can still be in it.
  A document's issue query (`api/issue-query.ts`) reads pages through the same reader, from the issue collection that filters rows by the reader's access.
  An issue that does not change is never lost, and the read that the change's event brings corrects the table; Finish of an interrupted table action has no such read.
  Every other issue list is read whole: `none`, `any`, a priority's list narrowed to the reader's own issues, to named statuses or to moved issues, and a project's open issues.
  Keeping the walk in one query lets the refresh scheduler finish it before reading again and keeps the previous complete rows visible meanwhile.

- An issue's "Referenced by": `features/refs/referenced-by-pages.ts` keeps one owner of the reads for each issue and surface, since the lists of one issue on one surface draw from the same cached pages, and a press, a refresh or a Retry in one of them decides what each other one may say.
  A list itself keeps only the number of rows it may draw and its own press that is out, and a press whose read fails leaves that number as it was.
  The server pages by offset, so a link that goes while a later page is out moves the rows behind it, and that page skips one.
  The refresh that follows brings the row back; where it fails, the count can equal the rows drawn while one is missing, so the new page's foot keeps Show more over more than one page, and a press with no held row left to draw reads again from the first page.
  A press that reads again and finds no more rows ends Show more until a later answer differs or a refresh fails, since the count can name a row that no page gives.
  That end says only that no more rows can be read: a list that draws fewer rows than the pages hold still names how many are left.
  A read keeps how many rows it was sent to reach, since the rows held or drawn when it fails do not say what somebody asked for: Retry goes on to that number, or to more where a later press or open asks for more.
  `features/refs/referenced-by-model-fixture.ts` states these rules apart from the list's code and checks them after each event of a sequence.
  Two checks beside it, in `features/refs/referenced-by-model-asked-fixture.ts`, take nothing from the list's code or from that model, so a mistake that both make still shows: no list draws more rows than were asked for, and no list that waits for rows is left without a read, those rows or Retry.

- A priority's history: `everyPriorityAct` in `api/queries.ts` reads it oldest first and without `api/whole-list.ts`, because it grows at its end, so an act that lands meanwhile shifts no page and needs no new walk.
  An act that commits after a later one can still land among the read ones, so its pages overlap by one row too, and the read starts again when that row is another.

- A live stream: `readStream` and `eventStream` in `api/client.ts` read it outside the browser's HTTP cache.
  A stream can share its address with a plain read, as a definition's draft does, and a browser holds a second read of an address back until the headers of the first arrive.
  A proxy can keep those headers until the stream's first word, and the plain read, which says that the definition is done, must not wait for that.

- Whole lists: `everyRow` in `@legion/contracts/whole-list` reads a list that `/api/v2` serves only in pages, such as the machine logins and the sign-ins, to its end, because rows past the first page would otherwise never be shown.
  Each page begins with the last row of the page before it, and a reading counts only if those two rows are the same, the total never changed and no row came twice; after three readings that do not count, the list fails to load rather than show too few rows.
  That check is no full guarantee: when a row joins among the rows already read as another of them leaves, the reading misses the first and still holds the second, until the next read.
  The followers of an issue or of a document are read in `session_id` order and then sorted newest heartbeat first, because in the server's default order each heartbeat moves a session, so a reading of several pages would seldom count.

- Content writes: the store in `features/writes/`, which retries a write under one key and keeps it across a reload, so no write is lost or made twice.
  What the ending of a write leaves open is decided once, by `endingOf` in `keyed-write.ts`: a write of which a send got no answer may have been saved, unless a handler of Dispatch refuses a later send under the same key, since Dispatch looks the key up first and names it on such an answer (`ApiError.beforeKey`).
  `KEY_REUSED` says that the key is another request's, for example of the same write at an address before it moved, so after it the write may have been saved too; `writeUnderKey` keeps that with the write.
  One refusal of a handler names no key, `THREAD_FORBIDDEN` for a comment that has no issue and no document, so after it the write may still have been saved.
  The store keeps that fact with the write, over a reload and a Retry, and each row of Pending changes and each alert of a keyed write reads it through `endedWithoutVerdict`, and gives the last answer of Dispatch after the doubt.
  A row that names a conflict offers no Retry, so it reads `endedWithoutVerdict` alone: after a doubt it says the doubt and the last answer.
  An alert takes the sentence from `doubtedNote` where it says in words of its own what the next press does, and from `stoppedNote` or `keptNote` where its Retry sends the same write.
  Where the handler gave that answer after a doubt, the alert and the row of Pending changes say the doubt and that answer, and the Retry goes by the answer as it does without a doubt.
  A Retry is offered unless Dispatch can never take the same request later without a change by the person: the codes of `REFUSED_EVERY_TIME`, such as those of a question that is answered or was edited, a conflict (`isConflict`), and a version that is no longer the current one (`isPreconditionFailed`).
  A token whose projects are refused (`TOKEN_PROJECTS_INPUT`) is one of them, although the same request passes once the person can see the project again: the form then sends it as a new press.
  So a closed issue and a resolved question keep the Retry, since the issue can open again and its questions with it, and a possible duplicate keeps it, since the other issue can be closed.
  `retryCanHelp` answers for it, and the alerts and the rows ask it alone; the alert on the card of a resolved question offers no Retry besides, since the field of the card still holds the answer.
  An alert with a short line of its own, such as the one of a reply, says that line only where Dispatch gave no reason (`apiErrorMessage`).
  The sentence on what a Retry does is left out for a hand-on and for a release of a claim (`repeatActsAgain`), since a second one can undo what somebody did in between.
  The alert of an upload made on the open page still offers a Retry after such a refusal, since its Retry reads the document it replaces again (a Retry in Pending changes does so only where that document could not be read, `NothingSentError`).
  The row in Pending changes of any write that names a version which is no longer the current one (`isPreconditionFailed`), such as an upload or an edit of a comment, says so and offers no Retry, since the row can only send the same version again.
  After an upload in doubt a page reads the list of artifacts alone, not the issue: a refused read of the issue draws its error in place of the page, and the file on the upload line would go with it.

- A write that two places draw: the row of the store, which Pending changes and the page both read by the write's subject, so neither says less than the other.
  A refused row stays until the reader discards it or presses anew, or until a Retry lands, and each place that draws its subject says it, whichever place made the Retry.
  `useSubjectWrites` gives such a place the row, with a Retry where `retryCanHelp` allows one; `useHeldDecline` reads the row of a decline, and `useHeldRefusalOf` the one that a row of the Inbox's list says.
  A place keeps for itself only which refusal it has read aloud, as `AskRetryRefusals` does for the Inbox, so a refusal is one alert and is not read again after a reload.
  A new press that stands for the refused one takes its row away (`replacesRefused`), but never a row in doubt, and only where the words of the person stand somewhere else on the page: a request for changes on a document and a changed answer keep their row, since the row alone holds the words, and a request for changes on a question does not, since its note is still in the box.
  Cancel of that request takes the row away in the same way (`takeAwayRefused`).
  The dialog of a decline is the exception to both: it keeps the refusal that it sent again, so its words stay while the Retry is out, and a new decline takes the place of a row in doubt too, since the dialog holds the note and a question is declined once.
  The findings on the form of The Spec stay on a card as long as the row still has that refusal (`form-refusals.ts`), and are an alert each time a card draws them.
  `useKeyedWrite` keeps one link from a failed press to its row in Pending changes: the id of the row.
  A Retry of the alert reads that row first: it waits for a send of the row that is out, sends the row again where its refusal retries under its key, and otherwise takes the row's place under a new key.
  A Retry of the row that lands ends the alert, and so does a Discard; one that is refused or stopped gives the alert that ending.
  So neither place offers a write again that the other has made.
  A list that unsubscribes or unfollows its agents draws the press from the stored write (`useListedWrite`), not from the press of its own page, so its alert and its held buttons go by the same outcome as the row in Pending changes, also after a reload and after a Retry in either place.
  The list draws its newest refusal alone, and none that is older than a press it has seen taken since; the row stays until the reader retries it, discards it or presses the same agent again.

- What a page does for a kept refusal: drawing only shows, and what belongs once is tied to the answer, with a mark in the row that it was done (`Writes.once`), since a page draws a row again at each visit and after each reload.
  The first card that draws the findings on the form of The Spec takes that mark and writes the note and the choice together (`takeFormFindings`), so what the person changes afterwards stays as they left it.
  The same mark guards the new read of a question after a refusal that says the question or its answer is another one now (`READ_AGAIN_REFUSALS`), and a mark of its own guards the choice that is filled from the answer that was sent.
  A new refusal of the row clears the first mark and keeps the second.
  The box of Request changes on a document takes no mark: it has the findings as its first text at each opening.
  The row also keeps which versions of the documents its press was about (`about`), written when the person presses and not again at a Retry, since a Retry under the same key can get the answer about the old versions.
  A card and that box take the findings only where the page shows those versions; a place that shows others says nothing of them, unless the person pressed its Retry there (`keptOfVersions`), and Pending changes says them in either case.
  The same holds for an Approve of the page itself whose document got a newer version while it was out: the place where the person pressed says the findings and fills nothing, and the row stays.
  A row without versions, which an older build kept, says its message and fills no box.
  Rows and drafts belong to one tab (`sessionStorage`), so two tabs that draw the same question have a row, a mark, a note and a choice each, and neither changes those of the other.

- What a Retry of an old line may change when it is refused or stopped: that line, and what the page shows of the version that the line was sent for.
  A note, a choice, an open change of an answer, the findings of the version on the page and the words about a newer line stay as they are, whichever place made the Retry.
  So the findings of a line fill the note and the choice only while both stand as that line sent them (`standsAsSent`), and a line about a question that changed gives the notice of it only on a page that still shows the question as it was (`answersThisQuestion`).
  A place that draws the line of one question or one document takes, of several, the one made last (`lastMadeOf`), not the one sent last, since a Retry sends an older one again.
  A line keeps the time of its first press (`firstPressedAt`), also when a Retry on the page takes its place, so which one was made last stays the same after a Retry and after a reload (`byFirstPress`).
  A list whose rows share one line, Unfollow on a question and Unsubscribe on an issue (`useListedWrite`), takes the one sent last.
  A Retry that lands changes the page as any answer does.

- The words of an unsubscribe: `features/issue/unsubscribe-words.ts`, since a person's unsubscribe is a request until the agent's own program reports it, and no page says "unsubscribed" before that report.

- Reader queries: when a session ends, `removeReaderReads` in `api/query-client.ts` removes the reader's queries, and the read state that a module keeps beside them.
  When another person signs in, the page loads again instead.

- Refreshes: `api/event-refresh.ts` alone maps an event to the reads it can change, `eventRefreshTargets` for an event this build reads and `unknownEventTargets` for one it cannot; query keys are literal arrays reused for the same data, so a key prefix reaches every read of it.
  A document version's validated text and a stored file's bytes have separate cache entries under the same artifact/version prefix, because a file can become a document while its earlier bytes are still cached.
  A change of access, and a resume whose replay is not complete, drop the lists of references, and the issue query that a document draws, before those are read again, because what was read before belongs to the old access.
  A lost connection alone keeps them: its replay brings each event that was missed, a change of access among them, so to drop them would only take the rows and the place from the reader.
  The reads that `lostConnectionReads` names, that issue query among them, go out again at once, and what they drew stays until Dispatch has answered them, because no answer is not a refusal.
  Only such an answer (`answerAfterGap`) may move the focus from a row of the timeline or an entry of the history that it takes away: an ordinary read or a change of access brings another person's act, which moves no focus.

- What a request is for: each request carries one of the words `initial`, `interactive`, `background` and `write`, which `api/read-purpose.ts` gives it.
  A read is `background` when the page starts it by itself, as for an event, a poll or the window's focus.
  Only code that runs before the first `await` of a read still knows what the read started as.
  A function that reads again after an `await` or in a timer therefore takes `sameRead()` before its first `await`, and makes each later read through it.
  Without that, the later pages of a background read count as a person's, in the server's access log and in the budget of the next item.
  Code that reads without an act of the person starts its read in `readingAs(backgroundRead(), ...)`.

- Background reads: `api/background-budget.ts`, one budget for all tabs of a browser, because each tab reads again what an event changes.
  Without it, one browser could send thousands of reads in a minute.
  The budget gives 30 starts at once and then one each 750 ms, so that all tabs together start at most 120 background reads in any 60 seconds.
  What a person does is not counted and never waits: a first load, a press, a write, and a view that opens and asks for a read.
  The refresh scheduler (`api/query-refresh.ts`) takes a start before it begins a read.
  A read that waits there is only owed: it blocks no button, and the person's own read of the same thing pays it.
  Each background request that the scheduler did not count takes a start of its own in `api/client.ts`.
  When a person asks for a read that waits there, its wait ends, also where the read shares a request with others (`promote` in `api/read-purpose.ts`).
  A person who reaches the end of a list during the list's own refresh, or presses the button there, ends the wait of that refresh too, because the next page follows it (`pagingHeld` in `components/row-paging.ts`).
  A view that only draws what the page holds, as an agent's name does, asks for no read and ends no wait.
  The budget is one record in IndexedDB, and where the browser has Web Locks, the tabs take turns at it.
  The tab that has the turn looks again at what it owes at least each 750 ms, so a read that an event names goes before a long list that still waits.
  A hidden tab takes no start and gives up its turn.
  The question who is signed in is therefore a person's read when another tab reports another person, when another tab closes in the middle of a sign-out, and when the server closes the live socket because the sign-in ended.
  If it waited, a hidden tab would keep the former person's page, or hold back its person's writes.
  A tab that IndexedDB refuses keeps a budget of its own, so several such tabs can pass the limit together.

- A document's text after a rebuild: a rebuild from the latest saved version saves no new version, so it publishes no event; each place that draws a document reads its text again on a window focus after a failed read (`useTextAgainOnFocus` in `features/doc/live-text.ts`), and the document's other reads follow once the place has text.
  A page that the server closed reads the text with a request that starts after the close, since a read that was out can hold the answer from before the rebuild.
  It reads the document's other data again only where that text is another object than the one it opened (`openedText` in `features/doc/ProofDocument.tsx`): TanStack Query keeps the old object where a read answers the same, and a text that changed and came back is a new one.

- Live views: `api/live-socket.ts`, one socket whose subscriptions resume from the revisions that the page holds.
  A view that got an error shows it until data arrives, and until then it subscribes without a resume: the server answers a resume with nothing where nothing changed.
  It keeps its revisions, since the server can still send it a delta computed from them.
  A view that was refused because its reader does not see its issue or project loses its data at once, so no page draws beside the error what is hidden now; the server has then ended the subscription, so no delta follows.
  A view that was refused because its reader does not see its project is asked for again once `api/event-feed.ts` hears a change of project access or of an access group, or has missed events.

- The address in Agents, Architecture, Artifacts, Inbox, Priorities, Project and Search: `lib/page-address.ts`, so every parameter follows one rule.

- Controls: a page draws search, sort and filter controls, tables, panels, radio or check menus and radio groups with the shared components of `components/`, and chips with `Chip`, `ChipText` and `ChoiceChips` of `packages/design`.

- The frame of a dialog that the design package draws: `features/shell/AppDialog.tsx`.
  The package's frame comes in `panel-parts`, the script that every page asks for right after its first draw.
  A dialog that is first drawn before that, or after that script was refused, is drawn with the package's `EarlyDialogPopup` for as long as it stays in the page, so no letter typed in it is lost.
  `components/EarlyList.tsx` does the same for a list and for a column's text filter.

- Parts of a page that stay mounted while they are hidden, as the tabs of an issue do: `components/KeptPanel.tsx` hides them, since a dialog stands at the end of the page and not in the part that opened it.
  It tells the dialogs of its part, which leave the screen with it, hold neither the page nor its keys meanwhile, keep their typed words and come back with it; a dialog of a part that is only `hidden` stays on the screen.

- Choosing a person: a button or field whose work is to choose a person draws `components/PeoplePicker.tsx`, so every page offers the same list, shows an address in whole, and takes no person's address in a field of its own.
  An "@" in a text, a table's own filters, which offer what stands in its rows, and the owner of a priority, which names a controller or a tree more often than a person, are not such fields.

- Timestamp order: `compareTimestamps` (`lib/timestamps.ts`), since the server's fractions vary in width, which text sorts wrongly, and `Date.parse` drops microseconds.

- Dispatch's clock: `api/dispatch-clock.ts` projects the `Date` of Dispatch's answer to the read of an agent's stored messages on the page's monotonic clock, so a step of the system clock moves nothing that waits on a window Dispatch keeps.
  In the agent live view, a person's steer or aside Send that no row carries waits below the session's streamed rows in the page that sent it, once a stored read holds it, until Dispatch's accept window has passed since its latest delivery attempt opened, and then stands at its stored place (`features/agent-view/send-window.ts`).
  It can wait there longer: the page's reading of Dispatch's clock is late by the time that read took and by any time the computer slept since, and a Send whose POST has not been answered keeps its place.
  A reload or another page draws it at its stored place at once.
  When a row that carries the Send arrives, late or not, the Send stands at that row.
  Dispatch can still accept a Send after the window, so the window's end says only where the view draws the Send, not that no turn will take it.

- Words selected in the Conversation tree while its lines move: `components/KeptSelection.tsx`, around the tree's lines and its three views, as around the Agents page's list and the Conversation's turns.

- Nearness of a long list's cards to the reader's screen: `lib/near-cards.ts`, one rule for the Conversation's cards, a long Inbox thread's earlier replies and the agent live view's turns, so a card far from the screen holds its work the same way in each; a list drawn in a scroller of its own measures nearness against that scroller, in its own heights; the live view also lets a turn's work go once the reader leaves it far behind, so a transcript read through whole keeps only the turns near the reader drawn in full.

- A long list on a page that scrolls: `components/RowWindow.tsx`, which mounts the rows on the screen and a few beyond them, reads the next page as the reader nears the end, and keeps mounted each row that its list names in `kept`.
  When rows come, go or change places, the list scrolls the page by as much as the row on the screen that moved least, so a row that leaves for another part of the list does not take the reader with it.
  A Board column names the card that has or last had the focus, so the keys go on from it far off the screen, and the dragged card, so it stays under the pointer while the page scrolls.
  The Agents page names each row that the reader opened and the item that has the focus.
  While a fold or a filter hides such a row, the page gives it to the list as `aside`: the list keeps it mounted and hidden, with its draft, and gives it no place.
  Lists that share one scroll, as the Board's columns do, give `sharedScroll` the place where they keep their rows' heights, and none of them then moves the page.
  Such a list mounts each row above its last mounted one until that row is measured, so a row that mounts above the screen later takes the space that it had, and the rows on the screen move with the page alone.
  The Board keeps its cards' heights while it is closed, so Back draws each card at its old place; a card that has changed since is measured again.
  Two columns can show one card in two versions while the column that it left has not read again, so each version has its own height.
  A project's Documents tab keeps its rows' heights in the same way, although it is one list: Back then finds its place, and a page that loads while the person scrolls moves no row on the screen.

- The reader's own scroll: `lib/readers-scroll.ts`, one answer to whether the reader has moved on for the document's, the Inbox answer's and the agent live view's keepers of the reader's place, so none fights a scroll that may still be moving the page, which WebKit's animated wheel scroll ends at the first write; the issue list's anchor (`components/ViewportAnchor.tsx`) is outside it, and so is the focus that a list gives back once it is read again (`features/doc/read-again-focus.ts`), which a press, a key, the wheel or a touch ends too.

- Keys: `useKeymap` (`hooks/keymap.ts`), one stack of scopes, so an open dialog's keys win.

- Keys typed into a document that stops taking text: `features/shell/typing-hold.ts`, which holds them so that none becomes a command, since the person who types has not seen that the cursor is gone.
  A hold starts where the field that has the cursor stops taking keys without an act of the person: the document's text, an answer box in it or its link address box is taken away, built again or turned read-only, for whatever reason and however long ago.
  The hold is about that field, so an answer box that goes holds the keys although its document stays.
  A writing box anywhere in the Inbox's reading pane counts as a box of the document that the pane draws, because the pane takes it away when it can no longer draw the document, or for another person's act; in a pane that draws no document nothing is held.
  The boxes in the pane's foot stay while the document is only away, as after a closed connection: the answer box of the selected question stands outside the document, and `features/doc/AnchoredThread.tsx` keeps the thread that is drawn at its block, so its reply goes on and nothing is held.
  The boxes of the other questions in the pane's document stand in it and go with it.
  What an act of the person led to excuses a loss, never the time at which it came: the focus moved on while the field still took keys, the person went to another page, or an answer was sent and nothing was written after it.
  Escape and Tab excuse alone what happens to the cursor in the same task, since they can lead out of a text.
  The router gives a page that a person opens a new number in `history.state` and lets a page that corrects its own address keep the old one, which tells the two apart also where a link opens only after a read, so code that writes the address itself passes `history.state` on.
  A page that goes back in the history by itself says so first (`holdThroughOwnBack`), as the Inbox in one column does when somebody else answers the open question, since that step looks like the person's own Back.
  The hold lasts until the cursor stands in a document's text that takes keys, or the person presses Control+M and then Tab, opens another page or presses the pointer outside the document.
  A press into the document ends it only once its text takes keys, also where the text is gone and the press lands where it stood, or on a button or a link, which takes the focus.
  A focus set by script on a control or in another field ends nothing.
  A modal dialog over the document has its own keys, also those that press a button in it, and the hold goes on when they have closed it, since the press that opened it, as on a picture or a comment's highlight, went into a text that takes none, or it opened by itself.
  A press of the pointer in a layer of the page's own, as in the comments sheet, ends the hold like one beside the document.
  A press in a modal layer that holds nothing to press, as on a picture at full size (`features/refs/PictureViewer.tsx`), only closes that layer, so the hold goes on.
  Tab alone is typing, as it is in the editor (`packages/proof-editor/ARCHITECTURE.md`), so it is held too.
  A held key reaches no listener and no focused control, going down or coming up, and a field that a script has focused takes no text, paste or composition either.
  The browser keeps its own shortcuts with Ctrl or Cmd and the F keys, but for those that move or delete in a text and those that the page or the editor binds.
  `main.tsx` imports it before every other module but `first-route.ts`, which adds no listener, because listeners on `window` run in the order in which they were added, and other modules add theirs as they load.

- What counts as sent: `sendMade` in `lib/key-send.ts`.
  An Enter in a writing box is a send only if a write was made while that key was handled, so no form has to say that it refused or swallowed one.
  Three Enters excuse the loss without a write, because the person was done there: one that closes its box at once, one in the link address box that shows no `invalid` event, and one in a box that is only read while its answer is out, as after a click on Send.
  `features/writes/useKeyedWrite.ts` and `features/conversation/useComposerSend.ts` ask for it as they make a write, before any wait, and give what it answers to the write (`refused` in `features/writes/write-store.ts`), which calls it once the write is refused; a write that the page keeps to send again is not refused.
  A refusal that comes after its box has gone holds the keys only where the person has pressed nothing and the same document stands at the same address since, so it takes no newer field and no other page.
  While that answer is out the hold keeps no element of the text that has gone, since a page can stand open for long after a send.

- The line that the first held key shows: `features/doc/HeldKeysLine.tsx`, where the cursor was, or in view where that is not.
  It says whether the text comes back, waits for a click, stays closed or needs a reload, and how the keyboard gets out.
  Its live region stands in the document empty before that, because a screen reader reads out only what changes in a region that it already knows.
  Where the whole document has left the page, as with a row whose block somebody else deletes, its line stands at the head of the page (`features/doc/lost-document-line.ts`), in a region that leaves the page with the last document and the hold.
  A page can keep a second copy of the document hidden, as the Plan panel does behind another tab, so the line asks for a copy that can be seen, and the cursor's place is read from the copy that had the cursor.
  The words follow what the editor takes, not that there is one: the text of the Inbox's reading pane takes no keys, but the box of the question that the person was answering does while that question is open, and so does the reply box of the thread that the pane shows, and a document whose edit the server refused takes none until it is built again.
  It asks for a reload only where the page's build is behind the one that is served (`features/doc/build-behind.ts`), because the server admits a page read-only for other reasons too, as to a plan that Legion has taken over.
  A press on the line ends nothing, so that its own Reload is still there when the click comes.

- The cursor's return: `features/doc/left-cursor.ts`.
  `ProofDocument` leaves the cursor's place with the hold before each change that takes the text away, and puts the cursor back once the text takes keys, but only while the hold stands, so a person who has gone elsewhere keeps the focus there.
  A long document takes keys long before it is drawn to its end, so the cursor comes back with the batch of blocks that draws its place, and the line asks for a click as soon as that place is known to be gone.
  A selected block, selected cells and a selection of everything come back once the last batch is drawn.
  It comes back only as what it was, else the line asks for a click: the text's own cursor in the text, that of a question's answer box in that box, and that of any other field nowhere, since the next key would replace words that the person had selected for something else.
  A hidden copy takes no cursor, and none comes back while a modal dialog is open, since the person may be writing in it: it comes back once the last one has closed and has given the focus back, which the page's own dialogs do up to a frame later (`features/doc/after-dialogs.ts`).
  A document that was opened by the link of a block goes to that block again when it is built again, but not where the cursor has come back or still waits, since the page would scroll away from the person who types.
  A link that the person follows after that, while the text is still being drawn, leads to its block once the text is drawn to its end.
  A Control+M that the hold has heard still leads out where the cursor is back before the Tab, because the line asked for both keys.
  The page scrolls to the returned cursor only where the cursor was in view as it left, so that somebody who had scrolled away to read, then or since, stays at what they read.
  A reload that the page starts by itself, or that the line's own Reload starts, keeps the hold and the place in `sessionStorage` for the next load of the same address; that load takes them out, so no later one finds them.
  The reload for another person who signed in keeps neither.
  They are written as the page goes and not as the reload is asked for, because the person types on in the old page until the server answers; `features/shell/save-before-reload.ts` says that a reload is the page's own.
  The value goes from an older build to a newer one each time, so the load checks its shape and takes one that does not fit for none.
  The page that loaded may draw no document, as with a row of an issue's page that nobody edits yet, so `features/shell/hear-keys-first.ts` brings the line at the head of the page along where a hold came over a reload, and imports it after the listeners stand, because a module that it named would run before them.
  Until the page has read nothing for a while and shows no placeholder, or until the longest time for a first load is over (`lib/read-observation.ts`), the document may still come, and the line says so.
  From then on the page counts as drawn for that load, whatever it reads later, so a press anywhere ends the hold, as the line says.

- Agents: `features/refs/AgentName.tsx`, or `useAgentText` for a string, so every surface shows the same title, state and link.
  The issues table, in Done and in Open, reads the names of the agents that it draws, because a project can have thousands of issues.
  It reads the names of every issue's agents only while the view searches, filters, groups or orders by them, or while the list of a filter by them is open.

- The address of a file that a stored text holds: `fileAtVersion` in `features/refs/file-address.ts`, so a picture or a link at an old file route is drawn by the address that the page itself uses for a file.
  The stored text keeps its address: a drawn link carries it in `data-dispatch-href`, which a quote, a copy and a click read.
  A handler that follows links in place leaves each link for which `downloadsFile` is true to `LinkClickHost` (`features/refs/link-open.ts`), which reads the file's id and downloads the file.

- The control that reads a list's next page: when the last page takes it away with the focus on it, the focus goes to the first row of that page, else to the row before it, else to the list's section (`hooks/useNextPageFocus.ts`, for an issue's Activity and a project's Documents).

- What a reader sees of a read: `ReadState` (`api/page-error.ts`), one answer for the page, its error, its `RefreshFailed` line, its name in the browser tab, its part of the margin and Approve.
  `DispatchQueryClient` records how each query's last read ended, since the query itself names only its newest error and clears that when a write puts its answer into the data; nothing but a read, or the loss of its answer, changes the record.
  A next or previous page's answer clears only a failure of pagination; a failed refresh of pages already held stays until a read from the first page succeeds, and its Retry reads from the first page.
  A page keeps what it shows through a later read that got no answer, under one `RefreshFailed` line with Retry, so the landing of a reader's own write takes no control away; once the line goes because its reads have answered, the parts whose reads had no answer either are read again too (`readUnansweredAgain`), since nothing else would ask them before the next event or the reader's return to the window; a version's text that is not text counts as no answer, since a proxy's page, or JSON that is no version, can come with status 200.
  Only a refusal takes the page away, since the reader may have lost access: a 4xx but for 408 and 429 (`isReadRefusal` in `api/client.ts`).
  The cache keeps a read's answer at a refusal, since parts that only add to a page draw from the same key; each view hides the rows that it makes from a refused read, and draws the error in their place (`useRowAnswer` and `useRowAnswers` in `api/page-error.ts`).
  Only an issue's steps, its handoffs, one handoff and Done's facts carry `discardOnAccessRefusal`, with which a refusal empties the cache (`api/query-refresh.ts`).
  A refused next or previous page is not a refusal of its list (`stateOf` there and `noteFailure` in `api/query-client.ts`): the rows already read stay, and its error stands where its rows would.
  A lost live connection and an event that names a change of access are no refusal, so neither takes a drawn page away.
  After such an event, and when Dispatch cannot say that the replay after a lost connection is complete, the reads of `readsKeptWhileDrawn`, which are those of `lostConnectionReads` but the document's issue query, and the check-ins, lose their answers at once where nothing observes them; the others keep theirs until they are answered or refused.
  The issue query that a document draws, the references of an issue and their counts go at once then, drawn or not, since a change of access can take single rows out of them (`discardData` in `accessChangeReads`).
  A read that loses its answer so forgets that it failed, but not that it was refused.

- A refusal outranks a later failure until a read succeeds, and the page draws the refusal's own error all that time, so a reader who lost access does not read about an outage.
  The thread open beside the list follows the read that lists it, also under a filter that asks for no threads.
  The replies drawn inline on a question or a request follow their own read under a line of their own (`saysItsRead` in `features/inbox/AskThread.tsx`); a thread's card and Done draw one line for the whole, and the Conversation and the margin draw none.
  With a refused issue, document or agent file go its name in the browser tab, and with an issue or a project's document everything of it in the margin, but not the reader's unsent words (`useMarginItems`); beside a document at its issue's address the margin stays.
  While the reader presses a card in the margin, a read with no answer changes nothing there until the press ends, so that no line moves the card from under the pointer; only a refusal acts at once.
  Where the app reads one item under more than one key, as an issue in its short and its whole form, a refusal of any of these reads stands for all of them; `api/other-reads.ts` names them.
  A refusal of an issue's list of handoffs stands for each handoff read of that issue too, and not the other way; each is then asked again.
  A refusal of one page of the members stands for every page, since Dispatch checks one right for the whole list.
  A refused attempt counts once its own read has ended with no answer, so one that a retry answers, or whose read is cancelled, takes no page away; a read that began before the refusal and answers after it counts as an answer.
  The first refusal stands until an answer, except that an older server's word that it has no such route yet gives way to a later refusal, within one retried read as between reads.
  `api/access-rule.test.ts` holds the states over random sequences of reads, and `components/PageError.test.tsx` where the focus goes.

- Outside that rule for reads are the places that give way to their error at any failed read:
  the delivery settings form, the margin's comments, the list of people, the collaborators, the broadcasts, the Verification tab and an agent's card on the Agents page.
  A read that only adds to a page, such as an issue's subscribers or a pull request's checks, keeps its data when a later read gets no answer.
  Its error takes its place where nothing was loaded, and at a refusal too where it reads `replaced` of `usePageRead`, as the count of subscribers and the requirement coverage on the old Spec tab do.
  A part that reads through `useKeptRead` keeps its data at a refusal, in the words of a read with no answer, and one that draws a query's own `data` keeps it with no line.
  `standsFailed` in `features/refs/reference-target.ts` tells only that there is no answer, so a part that uses it alone keeps its data at a refusal too.
  The Legion block, Referenced by, an issue's activity, the Conversation, the Reviews dialog and the check of a lost token's projects say a failed read in a line beside what they keep.
  So does an opened, paged list of an issue's references in Artifacts; the counts above it keep what they have without a line.
  The default assignees in Settings keep what they have under the line of the projects, and have a line of their own where Dispatch refuses the read or a listed project has none in it.
  The Legion daemons in Settings give each project's row to that project's own read, and the form to the list of projects, so a project added while the page is open takes nothing away.
  A part that reads the names of a list of references keeps those it drew while that list grows, until the read of the longer list has answered or is refused (`useReferenceTargets` in `features/refs/`).
  The old issue page's Threads tab draws its rows from several lists under one line: a refused list loses its rows, the open one too, and the other lists keep theirs.
  A refusal of the reader's unread replies, or of their Inbox, takes only the rows of "Waiting on me", whose count stays.

- The line of an issue page answers for the issue's own read and for each read that the shown view draws its rows from: a view names its reads (`useRowReads` in `hooks/row-reads.tsx`), so a part that only adds to the page is not among them.
  A saved version and a comparison count in the line of the page that shows them, an issue's or a document's, and so does an artifact at its issue's address (`PartRefreshFailed` there).
  In a panel that is not shown such a part counts nothing, and where no page collects reads it draws a line of its own, so that it never goes old in silence.
  A part that only adds to the page keeps its old answer at a refusal: the sidebar, the pinned items, the priorities, the marks in a document's text and the cards of the margin's questions and decisions.
  The margin's comments go, with the thread of them that a phone has open.
  In the body of a view of the new issue page, `RefusedReadLine` (`features/issue-page/slots/failed-read-line.tsx`) draws the error of a read that fills the view, so that after a save its Retry takes the focus of a row that the refusal took away.
  The Decisions view of the new page keeps the decisions and the questions out of that line, since it says itself that they are old.
  On the Dashboard, an error takes the place of "Waiting on you" while one of its reads has no answer.
  A count under Progress goes while one of its own reads has none, since it would count to zero; where only the checks' results have none, an error says so beside the other counts, as one in Phase does for the handoffs.
  Activity in Details has a line of its own for each of its reads beside the page's line.

- The conversation tree and its views (`features/conversation-tree/`) are drawn from one read, which counts among the issue page's reads while one of them is shown (`IssueRefreshFailed`), so an outage of the issue and its tree draws one line with one Retry; a refusal gives the tree's place alone to its error.
  While Plan is shown, that line also answers for the read of the plan's blocks, and for the tree only where a step of the plan serves a requirement, since Plan draws no tree otherwise.
  A read of the tree that Dispatch refuses only for its cursor, each time it begins again, counts as no answer, since the reader still has the tree.
  While an act on a row is out, a press or a key for another act on that row sends nothing, because the act's answer moves or replaces the row (`busy` in `useNodeActs.ts`); a save of words and Ctrl+Z always go out, so no typed word is lost.

- In the Inbox's Done, a refusal takes away answers and dismissed threads separately: a refused list contributes no rows, while another list that got no answer keeps its rows under the shared stale line and Retry.
  Elsewhere its questions, its threads and its number are one read of the server's (`api/inbox-one-read.ts`), so a refusal of any of them takes its questions and its threads away; the number keeps its last answer.
  Refused check-ins take only the rows that they alone give.
  Where the reads of a new Assignee choice get no answer, the page keeps its filter and its threads, and the error stands in the place of the questions: the last choice's rows do not come back, also while Retry reads.
  That error's Retry reads every failed read that the view draws, and its words say where the threads on the page are old too, so no second line stands beside it.
  While that read is out, outside Done, the loaded rows that the new choice holds too stand, or a skeleton where no question does, and the Filter panel shows no counts.
  `inboxDraws` (`features/inbox/inbox-draws.ts`) says once what the page draws from these reads.
  A press that chooses another list, or that starts the read of the threads, stays the reader's press until that read ends (`usePressOfRead` in `hooks/read-button.ts`), so the error of that read gets the focus that the pressed control had.
  A refusal passed on between the Inbox's reads ends with the answer of any of them, and one of the number's own with a list's answer, which carries the number.

- Approve and Request changes send nothing while the document they act on may be old, and say why in sight, because the reader would judge a text that may not be the newest; the Inbox's Approve answers a request that names a version, so it is free only once the pane has drawn the text of its version, which `VersionView` tells the pane (`VersionTextState`), and where the request names no newer version than that, whatever the state of the read.
  An answer that holds no text, such as a proxy's page, JSON without one, another version's text or a stored file, is a failed read and holds Approve: Dispatch lets a reader approve documents alone, so no request waits on a file.
  Where the pane itself says that the text is loading or could not be loaded, the reason beside the Inbox's Approve is for a screen reader alone.
  Beside an open comparison with the current text, a failed or refused read of that text, but not its first load, holds Approve, Request changes and their Retry, whichever chip shows it.
  The request comes with the Inbox's list, which can be read again without the document, so a request that names a newer version asks for its document once.
  Where the document's first read fails, the pane draws the request's card, which sends no answer and still asks back.
  Once Dispatch refuses the document, none of them sends anything until it can be read again, and once it refuses any document of an approval request, the Inbox's Approve does not.
  A refused text of the version that a request names counts there as its document refused, and the reason stands in sight, also when the reader is back on another document of the request.
  An approval request that is drawn as a question's card (`AskCard` or `DashboardAskBody`), as on the Dashboard, in the Conversation, in the margin or in the Inbox drawer, does not read its document, so it still sends; Dispatch refuses a reader who lost access.
  Request changes in the Inbox also waits for the visible text, and sends nothing while a read of any document of its request is old, failed or refused.
  In the card, that holds its first press, Send request for changes in the foot, and the Retry of a request for changes that has stopped; none of the three waits for the first read of another document of the request.

- A kept review keeps its document read, other covered documents and shown text with it, so Retry in the corner notice is held while one of those reads is old, failed or refused, also after the document's controls have gone or the page has loaded again.
  A review beside a title names the version that its reader saw, so Dispatch refuses its Retry once a newer one is saved; the row then offers no Retry and keeps the reason until the next review of that document.
  An answer from the Inbox carries `expected_edited_at`, so Dispatch refuses its Retry with `ASK_EDITED` once a document of the request has a newer version; only a review that an older build kept names no version, and its Retry can go to a newer one.
  A read that is not started or is still out, as after a reload, holds neither Retry nor the automatic resend of a recent review; one known to be old, failed or refused holds both, and Discard stays available.
  A mounted chip replaces the text version it shows and the current text of a comparison, and the page read unless a chip with the kept one is still mounted; the other covered reads stay.
  An Inbox Approve kept through a reload carries the same reads, and takes a newer version only once the pane has drawn its text.
  Its Retry in the corner notice asks the pane's rule: it sends nothing once Dispatch refuses a document of the request or the text of its newest version, or while the request names a newer version than the pane showed, and it still sends where a document may only be old.
  Once stopped, that Retry also waits for the text while the pane is open and has loaded the request's document.
  The reads of both are stored in a field of their own (`reviewScope`), beside a form that an earlier build knows: a review is a `review` write whose detail holds its reason alone, and an Inbox Approve is a plain write.
  An earlier build deletes a kept write whose kind or detail it does not know, and with it the key and the reason.
  One that such a build kept has no such field, so a review asks the document's own read and an Inbox Approve is sent, since it names the revision it answers; a review that it kept as a plain write takes its reason from the request.

- A page's error is `components/PageError.tsx`, or the issue page's `IssueLoadError.tsx`; Collaborators, Plan tasks, Verification checks, delivery settings, margin comments, agent exchanges, broadcasts, document reviews, deleted documents and subscribed agents draw `components/SectionError.tsx`, with every read of the part.
  The Pinned tab's `QueryError` uses the same focus rule through `useErrorControl`.
  Its Retry or way back takes the focus that went with the page while the reader's press lasts (`takeFocusOfReplaced` in `components/focus-place.ts`).
  A refusal has no Retry, so an error with no way back either hands that focus to its own link, else to the nearest idle control in sight before it in its part of the page, else to that part (`landAtError`).

- Beyond the press, a page's error takes the focus after a save of the reader's own, also one that armed no press: a menu's, a number key's, or one of a box that saves as the reader leaves it (`pressOfSave`).
  The page does not keep which control a save was made from, only its saves: how many are out, and when the reads of the last one that was or may have been made had their answer (`pressSaveOut`); a quiet write and one that the page makes (`writtenByThePage`) are none.
  The shell ends them as the reader goes to another page (`endSavesOfPage` in `app.tsx`): an issue with its tabs, threads and documents is one page, a project with its tabs is one, and each document of a project is one of its own.
  While one is out, and for `ACTION_BOUND_MS` after its reads, the error takes the focus if the control that has it goes with the place, also where the reader has gone on to another control since, or went while the save was out.
  A reader who is in a text box and has typed there since their last save is not moved, since the next Enter would press that button (`typedSinceSave`); a typed key counts too, since a date box reports nothing before its date is whole.
  Where the control that goes had been scrolled out of sight, the button takes the focus without a scroll, so what the reader reads stays in place.
  Enter in the box ends that at the next save, and so does a save in the task in which the reader presses a key, clicks or leaves the box, or one that the box makes by itself after a pause; a save that had waited and starts while they type does not.
  The error asks that as it renders, while the old page still stands (`useFocusOfReplaced`), or from the control that had the focus last, where that went while the save was out; a reader who took it off every control is not moved, and an error in the Inbox takes none after the press (`FOCUS_ENDS_WITH_PRESS`), since another person's act there leaves the focus on the page.
  It asks as it is first drawn, and again each time one more of its reads takes its content away (`useErrorControl`), since a list drawn from several reads can lose its last card at the second refusal; at no other draw, so a card that another person takes away beside a standing error moves nobody.
  A way back that is drawn only once a later read answers, as "View artifacts" after the list of deleted documents, takes the focus then, unless the reader has pressed or typed since (`oweFocusOfReplaced`).
  A dialog that closes hands its press to the control that gets the focus back, with what `Keepers` holds: the writes and the reads that are out.
  An error that took the focus goes again when a later read answers, and its control then gives the focus within that same time (`giveFocusBack`), in the Inbox too, to a control in sight at which no key acts at once: first of the part that the error stood for (`partOf`), then of the region, else to that part itself, since the reader's next key would press whatever button got it; a control that sends, or throws away what the reader typed, says so with `data-acts-at-once`, which the held parts and the shared Button with `pending` set supply by default, while `useReadButton` clears it for read-only actions; a submit button, a select, a switch, a checkbox and a radio button count as acting at once by themselves; where the reader had scrolled the error's control out of sight, the part takes the focus at once (`Sight` tells the reader's scroll from the page's own move); the Retry of a read's error that the reader pressed follows the same rule (`errorGoes`); where a read of the error has not answered, something else took the error away, and the focus stays on the page.

- When another person signs in on a page, the page loads again (`AuthGate` in `app.tsx`), or the rule above for a failed read would keep the first person's pages drawn through an outage: emptying the cache is not enough, since a stopped write of the first person puts its old data back and a late read can still store its answer.
  Another person is anyone but the first one signed in on that page (`takenOver` in `features/writes/write-store.ts`), also after a session that ended in between; the same person who signs in again keeps the page and the unsent words.
  The browser's storage and its history outlive that load, so what the first person read or began is kept there under their login, as a table's interrupted action is, or drawn for them alone, as the agents that their broadcast left out are; an interrupted action whose record names nobody is shown to nobody, since its Finish would write as whoever presses it.
  The one exception is an unsent edit of a document that an older build kept without a login: `/unsent-edits` shows it to whoever is signed in, so that its words can still be found.
  The sign-in check can name the other person before the write store hears of it, and still names the first one while nobody is signed in, so each of the two is compared with the first person and not with the other.
  The abandoned sign-out check and the push device's owner check use that same query (`readWhoAmI` in `api/queries.ts`), cancelling its older fetch before they ask, so a confirmed new person or ended session reaches the shell even if every later read gets no answer.
  The push device's check asks outside the lock that every tab shares, and reads the enrollment again before it removes one.
  Work held for another tab's sign-out, or for one whose end is not known, goes only at that tab's word or at Dispatch's own `NO_IDENTITY`; any other 401, such as a proxy's, hides the page and keeps it.
  While this tab's own sign-out request is out, any 401 counts as its end.
  A session that ended stays ended through a sign-in check that gets no answer, until a check names a person.
  Once another tab, or an answer of Dispatch, tells that somebody signed in or out (`askAfterSignInNews` in `api/query-client.ts`), a page that shows a person asks again until a check is answered, and in no other outage, since the Inbox's Retry and its number read the same check.
  The shell leaves the screen first, so that its composers keep their words for their owner; then the first person's writes stop and the draft stores change hands, so that no leave prompt asks the second person about them; then the page reloads, once, and shows a Reload button where it is still there after `SAVE_BOUND_MS`.
  From the moment a check names another person, the write store starts and keeps no write: a box that saves as it closes, or an upload that still reads what it replaces, would send the first person's words as the second person.
  Nor does it once that person has signed out, since the write would name nobody and go out as whoever holds the cookie; after a session that ended by itself the check still names them, and the write waits for them.

- Words selected in a list whose rows move: `components/KeptSelection.tsx`, around the Agents page's list and the Conversation's turns, so a row that moves takes no words from the reader's selection; words whose row is folded now, or with other words between their ends, are not selected again, nor are any once the focus has moved.

- Focus: a control that cannot act is held (`components/held-press.ts`), not disabled, which would drop the reader's focus; a press that writes and removes a control hands the focus on through `components/focus-place.ts`, and one that writes nothing through `components/press-focus.ts` (below).
  The press follows its write (`pressFollowsWrite` in `features/writes/write-store.ts`): it stays live while the write is out, however late, then until the reads that its callbacks start have an answer, and it moves the focus only from where it put it; where the ending leaves open whether the write was made, it stays until `ACTION_BOUND_MS` after that end, and an answer to one of those reads that comes later starts that bound again, so a removal in that time hands the focus on whoever made it, since the page cannot tell; a refusal that is Dispatch's verdict, except of an issue's priority, which moves its card or row (`issue-field-writes.ts`), or a control held with nothing to do, keeps no press live.
  A press with no write ends after `SEND_DEADLINE_MS`, so the queue of a thread's actions (`useCommentActionQueue`) keeps the press of an action that waits behind another comment's until it is sent or dropped, or its view goes.
  A keyed write ends with its callbacks, and its press lasts until Dispatch has answered the reads that they start: each read that its `onSuccess`, `onSettled` or `reread` starts before its first `await`, and its `onError` where the write may have been made (`notingReads` in `api/query-client.ts`).
  What counts is the answer to the write's own read, also where it is queued behind an earlier one that a hidden tab or a lost network has paused, or the next answer where it got none: so the control can be pressed again while a late read can still take it away, and the focus is handed on when it does.
  A write that does not go through `useKeyedWrite` keeps its press the same way through `pressThroughReads` (`api/read-bound.ts`): the write store runs each kind's `landed` and the read that a write names (`rereads`) through it, and its `undone` where the write may have been made, and the composer's send, the selection bar's Snooze and the kept edits call it themselves; a `useReadBound` hold and a press on a list of agents (`useListedWrite`) keep their press until the query has an answer.
  A press also ends when the reader goes to another path, by a "Go to" shortcut (`goTo` in `app.tsx`) or by Back or Forward; a "Go to" the page already shown leaves the reader there, and the Inbox's own Back changes only the query, so both keep the press that their hand-off needs.
  A reader who moves the focus out of the press's places leaves the press: it moves the focus no more, even once the focus comes back, since a focus moved back by a key or a script grants it nothing (`leftPress` in `components/focus-place.ts`).

- A browser scrolls by itself where a draw makes the page longer or shorter, to keep its place in it; only a scroll that moves the control the other way on the screen, with the page as long as before, is the reader's (`carriedByScroll`).
  A reader's scroll does not end a live press: when its own landing removes the control out of sight, the site's own hand-off places the focus, and where there is none, the surviving part or region takes it without a scroll.
  Site-owned hand-offs still decide whether the loss belongs to that press, so another writer's removal or a deliberate departure grants no fallback.

- A box or a form that sends its text on Enter arms a press too (`heldField`, `ARM_ON_PRESS` or `armAcceptedPress`); the browser then clicks the form's submit button itself, and that click is no press of the button, since the reader's focus is in the box.
  So does a write that no press starts by itself, as it begins: a box that saves once typing rests, a list that saves as it closes, and a file that arrives after the reader chose it.
  An action that a held control accepts after the reader left its press starts a press of its own (`armAcceptedPress` and `armAcceptedHandOff` in `components/focus-place.ts`), and one while the reader stays joins the live press; a focus that only comes back starts none.
  A Priority pick on a Board with lanes, from its write on, or a move on the Board follows its card until each drawn column that the card can leave or join has answered a read begun after the write ended; a pick then also follows it through the pages that the lane reads by itself (`features/project/board-answers.ts`).
  Escape out of the card, or a press or a focus outside it, ends both; a focus on any control of the card does not.
  From the draw of the move on, the same control has the focus when the card is drawn again; while the check before a move is out, the card itself gets it.
  A native label press belongs to its associated held control, except when the reader presses an independently interactive descendant of the label.

- A button that starts a read is `useReadButton` (`hooks/read-button.ts`), directly or through `QueryError`, `DetailsErrorLine`, `FailedReadLine` or `ReadStepButton`, the step of a pager: it is held, with its busy words, while one of its reads is out, also while a read waits for the network, when `isFetching` is false.
  A press on it while a read holds it sends nothing, but counts as the reader's press, so the focus is handed on when that read's answer takes the button away.
  Its press has no limit of time while a read is out, since a landing that comes after `SEND_DEADLINE_MS` still takes the button away; where its own read got no answer, the press lasts `ACTION_BOUND_MS` more, once, for the read that the page starts by itself.
  The button hears of its read only after the click, so the press waits `FRAME_WAIT_MS` for the read to begin; behind another read of the list, such as its refresh, that wait starts once the other read has ended.
  It ends when the button's place goes, so that another person's removal later is not taken for the reader's.
  A cached destination does not end a pager's press: its page-change read can still refuse it and replace the focused control; a later background read starts no press and makes neither step busy.
  A press of Done's tab, sort, page size or filter in the Issues list lasts until Done has answered, also while the page still asks which build serves (`features/project/done-issues-data.ts`).
  A landing after a press, after a save, on the control of the error that took a page's place, or handed on from a landing before it is on record (`focusGiven` in `components/focus-place.ts`) until the reader moves the focus or leaves the page: a read button, or an error's control, that has the focus so hands it on in turn as it goes, once its own reads have answered, with one limit of time from the first landing on (`giveFocusBack`).
  A switch to another window is no move of the focus and leaves the record.
  Whether they have answered is asked at that moment (`stateNow`), since React takes the button away without drawing it again; a read that carries only a flag counts as answered where it was out until then, so an error of an item that another person can remove, such as a card or a comment, needs the read's own state.
  React lets go of a button before it runs the layout effects of the draw that leaves it out, so the button keeps the reads that it was last drawn with in such an effect, and is asked about those.
  The place that draws the button stays drawn while the read is out, through a retained read state or failure count; `usePageRead`, `readFailed`, `standsFailed` and callers' retained failures serve that purpose, since `isError` is false as soon as a first read is asked again.

- Where the focus goes once a press's control has left the page: the press goes on at the control that the app then gives the focus, however the app gives it (`armPress` in `components/focus-place.ts`), since every act of the reader ends the press or is a Tab, and a control that the reader reaches with Tab is theirs.
  In a dialog or a popover of the package, the library puts a lost focus on the popup's own frame at once, and again a frame later (`restoreFocus: "popup"`), and no prop turns that off; so the frame yields to that call: it takes the focus only once no landing is owed (`landingAhead`), no press is out and the focus is still lost (`frameYieldsToLandings` in `components/focus-place.ts`).
  A call with options, or one after a new press or key, puts the focus on the frame at once.
  A hand-off that a control's ref cleanup finds belongs in a layout effect of the same commit (`hooks/useFocusHandOff.ts`): React reports no focus event while it removes nodes, so a place that keeps note of the focus misses a move made there.
  A site whose own hand-off places the focus registers as an owner of a press's loss of a control inside it (`useFocusLossOwner`); once a press's control has left the page, and before that module walks the page for the loss, it asks the owners around the lost control from the nearest outward, and the first that takes the loss answers it, so the walk of a press that its write keeps live does not override the site's own hand-off; a control that its landing only disables goes straight to the walk.
  When a selection bar parks the focus on a leaving row's checkbox, the press keeps that ownership for a refused read but yields to the bar's owed landing while the checkbox remains in sight; a reader who scrolls it away keeps the surviving-part hand-off.
  Before the agent workspace's generic pane fallback (`features/agent-view/workspace-focus.ts`) answers a lost control, `resolveHeldControlLoss` (`components/focus-place.ts`) resolves that exact loss through the active press's saved place and site owners; explicit workspace structural and resize hand-offs retain priority, and a pending claim defers to the site's request-settlement handler instead of starting a workspace fallback.
  An editor or composer that the reader closes gives the focus back to the control that opened it while that control is drawn, else to a control or region that stays (`hooks/useFocusHandOff.ts`; the issue page's composer through its own give-back in `features/issue-page/IssueComposer.tsx`); a close they did not make moves nothing, except in the places that the item on focus without a press names.

- A second press: in the Inbox the next item takes the place of the one just sent, so a second click on Answer, Approve or Reply would send that one too (`features/writes/second-press.ts`).
  For one second the next item refuses a press at the same spot or with the same keys (Enter and Ctrl+Enter are two).
  Its button is not held meanwhile, unlike a control that cannot act: a press works at once when it lands more than 24 px from the click that sent, or from the click that opened the item when nothing was sent, and from every click at that spot since then.
  For a finger, the same spot is anything within 100 px, since a phone takes two taps that far apart for one double tap.
  Text the reader puts in without a key ends the run as a typed key does: a paste, a drop, a replacement such as a spelling fix, and WebKit's dictation, whose input event has an empty `inputType`; a held Enter and a click on a radio or checkbox do not.
  An item also refuses a press like the one that brought it: the second of two taps on a list row would land on its Approve.
  An item takes at once a repeat of the action that sent it, so that a Retry works, also on a row that leaves during its send and comes back refused.
  An answer or an approval takes that repeat at once only while it would name the version the first send named, since Dispatch refuses a send for a version that changed and the words were written for the old one.
  Each send names its action (`PressAction`): an answer, a question back, an approval, a decline and a reply are different actions, so a press on Approve like the one on Reply that asked back waits out the second.
  When the reader pressed at that spot or with the same keys again after the item left and before it came back, or while it was held, that press can have opened it anew or the documents that free it are unread, so a Retry then waits out the second as any other press does.
  Cancel of a form and a press that closes the Decline dialog start the same second, since each can uncover a button that sends.
  In Pending changes and in the sign-in page's kept changes each row is an item, since the focus goes to the next row's button after a press; Discard and Stop trying start the same second (`features/writes/PendingWritesIndicator.tsx`, `features/writes/KeptWrites.tsx`).
  The second starts again when an answer, approval, decline or question back lands, when the sent item leaves, when the next one comes, however late, and when Approve becomes free after any hold, such as its request's documents loading, a text that failed, an older version on the screen, or the reader's question back or upload being out, since each of the four can bring a button under the reader's hand that they have not read yet.
  When the version that Approve, Answer or Send request for changes would name changes, none of the three sends until a second after the new version is drawn, at any place and by any key, and no other press or key ends that second early, since nobody can have read the new version in that time and the line that tells of a refused send can move the button further than 24 px.
  When the reading pane holds these controls until it draws the version they name, that version changes when the pane draws it, so a version the reader picks to read changes none.
  A press whose pointer or key was down when the version changed sends nothing however long it stays down, since it went down on the older version; the next press goes by the second.
  A question back, a decline and a reply name no version, so a change of version holds none of them (`NAMES_THE_VERSION`).

- Focus of the button for more rows, in Waiting on you, a tile of Progress and Threads: it goes away once no row is left, after the reader's press or because another person took the last rows away.
  Its focus goes to the first new row, else to a control that stays (`features/issue-page/first-new-row.ts`).
  The page moves to that place, unless the reader scrolled after the press or, where no press waits for its rows, the reader does not see the button: it stands outside the window, or behind the title or the box at the foot.

- Focus where a control goes away without a press of the reader: a thread card that stays in its place takes the focus when a read or another person removes its reply box or its failed action's line (`features/margin/ThreadCard.tsx`); where the reader's own press removes them, that press places the focus (`causedByReader`).
  The focus on a failed action's line goes in the issue page's facts to Resolve or Reopen, else to Pin (`features/issue-page/FocusedNodeFacts.tsx`), and in the Threads tab to the turn, as does the focus on an action that is offered no more (`features/issue-threads/ThreadActions.tsx`).
  An action in the Threads tab is offered no more once an act that this page sent on the comment was saved, was already decided or got no answer, until a read of the thread that began after the act ended succeeds; after any other failed read the actions stay (`actNotReadBack` in `api/query-client.ts`).
  The focus on the Retry of a thread's failed read, and in a reply box that goes before its thread was ever read, goes to the thread's first turn, in the Inbox and in the Threads tab (`features/inbox/ThreadBody.tsx`).
  On the Dashboard, the focus in a waiting thread goes to the heading "Waiting on you" when the thread leaves the list, also after the reader's own send (`features/dashboard/WaitingList.tsx`); the heading takes no typed character as a shortcut.
  In the list and pane that the Inbox and the Threads tab share (`components/list-pane/ListPane.tsx`), a loss of the focus after the press belongs to the Inbox's rule only where the page sets `focusEndsWithPress`.
  Elsewhere the pane hands its focus on after the reader's own save: to the pane drawn in its place, also the one that says that the item can no longer be seen, else to the tab's own section, and from there to the next pane that is drawn in the time of that save (`passFocusGiven`).
  The focus of a new thread's box waits on the page's `main` until the thread is drawn.
  In the single-item layout a key on a row that opens the item puts the focus in its pane at once, also while the item is read (`useReadingViewLanding` in `components/list-pane/ReadingView.tsx`).
  The reader's own Back or Escape from an item that left the list puts the focus on the row at that item's place, else on the list (`components/list-pane/pane-selection.ts`).
  Where the page leaves the item by itself, the focus stays where it fell.
  The focus on a kept draft that the composer offers goes to its field (`features/conversation/MentionComposer.tsx`).

- A press or a key that takes its own control off the page and writes nothing hands the focus on too, through `useFocusAfterPress` (`components/press-focus.ts`), which the shell installs once; the sign-in page has no shell, and its kept changes hand the focus on themselves (`features/writes/KeptWrites.tsx`).
  It acts only where the focus is lost, no press is armed any more and no owner of the place takes the loss: the element that the part which left had named (`focusGoesTo`) gets the focus, else the nearest control of the region, else the page's main part.
  When a modal dialog left with the press and no dialog around it stays, no control is near it, wherever it stood in the markup, and the main part gets the focus.
  While a dialog around the control stays, such as the Inbox drawer, the focus stays in it: a named element is looked for only there, since the page behind the drawer can hold one of the same name.
  The names are read at the press, since React can keep the part and only hide it or give it another name, and a control that has left it leads to no part any more.
  A page that draws its next view before it moves the address, as the issue page's stage does, holds the hand-on until that move (`pageMoveAhead`), since the view takes the focus itself.
  So does a Markdown redraw over several tasks (`features/refs/useRenderedMarkdown.tsx`) while it holds the focus of a part of its text, since it gives that focus to the part's new copy.
  In the Inbox only a control that names its landing and a modal dialog that closed hand the focus on, since its panes place the focus of every other press themselves, some once a read has answered; a control there that no pane answers for has to name one.
  After a press with the pointer it passes over a control at which the reader's next key would act at once, such as another Discard, and after a move inside one page it gives the main part the focus instead of a control near the link.
  The keys of the page act from the main part as from the page body once this hand-on, a dialog that closed or Pending changes has given it the focus, also when the focus went elsewhere and a part gave it back: a condition on whether a page key may act asks `readsThePage` (`lib/page-main.ts`), and one on whether the focus was lost asks `focusOnDocument`.
  The skip link, a move to another page and a click beside the controls of the main part end that, since the next Tab then goes into the main part.
  A repeated Enter, Space or digit that has picked, that reaches another element than the one its key went down on is cancelled on the window, before the page's own keys (`components/focus-place.ts`), so a key that the reader still holds acts on nothing that the focus moved to; so is an Enter or Space that the page never saw go down; an input method's repeat passes.

- When the margin's list draws a thread card in another place, a focus in the card goes along (`features/margin/ThreadList.tsx`).

## Layout

1. A component that shows several elements in a row puts them in named groups in a fixed order.
   Each element belongs to one group.

2. When a row is too narrow, a whole group moves to the next line.
   Entries may wrap inside a group.
   Text wraps or truncates inside its element, leaving space for the next element.
   A truncated element exposes the whole text as its title.

3. A closed list of chips from data shows at most 10 entries and a `+N` control that reveals the rest in place.
   `web/src/components/CappedGroup.tsx` implements the disclosure and marks the group with `data-layout-group`.

4. Content fits horizontally or truncates with an ellipsis.
   A code block, a picture, a data table, a board marked `data-layout-scroll="board"` or an issue map marked `data-layout-scroll="map"` may scroll inside its own box.

5. A header or row shows an element when the reader acts on it there, when it reports something wrong now or when it shows the item's place in a tree or an order, such as its parent or priority.
   Put each other property in Details as a label and value.
   Show a property once if it is already visible on the page at every width outside a closed disclosure.
   Remove a property only after a check finds that nobody uses it, and record that check in Dispatch first.
   At narrow widths all properties remain reachable as their groups wrap to the next line.

6. A change in what is shown or where it appears follows a state the reader can see or set.
   The reader sets the width and opens each disclosure.

## Page design

- Give each screen one primary element and place the surrounding controls after it.
  Use `text-xl`, `text-sm` and `text-xs` (20, 14 and 12 px) for type, and space elements in 4px steps.
  Use colour to indicate state.

- A mark that only its colour draws, such as a bar, a line or a dot, also names a system colour for forced colours, in its class list in `web/src/theme/classes.ts`.
  Use `CanvasText` for an ordinary mark, `Highlight` for one that must stand out, such as a late bar, and `LinkText` for a link.
  Forced colours replace every colour that is not a system colour, so without one the mark vanishes or looks like the others.
  `e2e/timeline.e2e.ts` checks the timeline's marks under forced colours.

- Explain how to use the app on a help page, with those explanations kept out of text below controls, placeholders and tooltips.
  When an icon or a control's position communicates its purpose, omit visible text and keep an accessible name (`aria-label`).

## What not to do

- Do not write Markdown into a `window.confirm` question: the browser draws it as plain text, so a command in it stands in quotes.

- Do not hide a datalist's arrow without giving it a width of zero (`features/issue/RepoControl.tsx`): Chromium keeps the arrow's room in the box even where it draws none.

- Do not draw the margin's comments in the order of their pages (`features/margin/useMarginItems.ts`): a reply moves its thread to another page, so the margin sorts what it reads by time.

- Do not import the editor stack (`prosemirror-*`, `yjs`, `y-prosemirror`, `y-protocols`, `@milkdown/*`, `@hocuspocus/*`) outside `features/doc/editor.ts`; this package declares none of it.
  It comes through `@legion/proof-editor` and its entries (`@legion/proof-editor/testing` in tests), so editor code, and each fix of an editor gap, stays in `packages/proof-editor`.

- Do not write a class into editor DOM, which ProseMirror reads as an edit; use `ProofEditorHandle` decorations.

- Do not load a script or a worker from outside the build or from a `blob:` address, load an image or a font from another site, or turn text into code (`eval`, `new Function`).
  The server sends each page a policy that refuses them (`packages/envoy/internal/dispatch/routes/page_headers.go`), and the page then lacks that part with no error of its own.
  A worker follows the policy of its own script, which alone may compile WebAssembly.
  A form that the browser sends by itself may not lead to another site, also not through a redirect: the server answers it with a page that goes on (`writeOnwardPage` in `github_link.go` beside that file).
  A Vite development server sends no policy, so only the browser suite shows a refusal (`e2e/csp.e2e.ts`).

## Build and deploy

`bun run build:web` writes `web/dist`.
Tailwind reads every web source for its classes, also one that no JavaScript import reaches, so the Bazel build declares them all.
The Envoy image (`packages/envoy/docker/Dockerfile`) builds and ships it; it has no release of its own.
In Bazel, the route budget reads the production bundle and its Vite manifest; the image packages the same files without the manifest.
The browser tests use a separate bundle that includes their test hooks.
In a rolling release a tab can meet the other build's server, which the suite's two-process mode checks (`e2e/README.md`).

The first script runs `web/src/first-route.ts` before any other module.
It starts the opened page's own scripts, and on a Markdown page the Markdown engine's scripts, with the same `import()` calls that the router and the engine make later, so each script downloads once.
It imports only the pages' loaders (`web/src/route-loaders.ts`) and the engine's loader, not the route table, so it stays near the start of the first script; `web/src/first-route.test.ts` checks that order and those imports.
Fetch hints in the page were tried in its place and downloaded each page script twice.

`KEPT_IN_FIRST_SCRIPT` in `web/vite.config.ts` names the files that stay in the first script although only scripts that load later use them: Search, and beside it the pages or, for `answer-status.ts`, the answer card.
A file that is not in the list goes to the scripts that share it, and those of the pages have limits of their own (`web/route-budgets.json`); if a file in the list is renamed or moved, the build stops and names it.

The notification worker does not handle page or asset requests, so installing it leaves the rolling-release notice and failed-download recovery in the page.
Its script has no build-specific imports or data, so the same worker runs through a rolling release.

## Where to start

- `web/src/route-data.ts`: every page.

- `web/src/api/client.ts` and `web/src/features/writes/`: how the app reads and writes.

## Component notes

The notes in `.dispatch/architecture/` at the repository root that describe this package:

- [`dispatch-web.md`](../../.dispatch/architecture/dispatch-web.md) describes this web app.

- `.dispatch/architecture/dispatch-agent-conversations.md`: the live view of an agent, `web/src/features/agent-view/`.

- `.dispatch/architecture/dispatch-broadcast.md`: one person's post to several sessions, which Dispatch writes as a direct post to each, sent from the Agents page, `web/src/features/agents/`.
