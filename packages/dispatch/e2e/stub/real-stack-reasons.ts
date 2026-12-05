/** Why each spec file's remaining rows stay on the real stack, read by `e2e/tools/row-map.ts`.
 *
 *  dispatch://INFRA-1407's k2 asks, for every row the change did not move, the server behaviour
 *  its assertion depends on. A file's reason is in one of two places:
 *
 *  - **The list below** holds the reasons of the files that were there when the list closed. A
 *    change to one of those reasons is made in the list.
 *  - **The file's own header** holds the reason of a file added after the list closed. The
 *    reason is a `/**` comment at the very start of the file, and `headerReasons` reads it as
 *    the generation reads a stub file's header. So two changes that each add a file with its
 *    reason change no common line.
 *
 *  `realStackReasons` holds the list's entries first, then the headers' reasons. Where the list
 *  names a file, the list gives its reason, and its header is not read.
 *
 *  A reason names what the server decides for that file's rows: the four shapes
 *  `packages/dispatch/README.md`, "The stubbed layer", sets out. Where a file's rows stay for
 *  more than one, the reasons are joined with a semicolon.
 *
 *  A file whose every row moved has no reason, and neither has a file no project of this
 *  listing runs - the multiprocess specs among them, which the generation never names. The
 *  generation refuses a file it lists that has no reason, and a reason for a file it does not
 *  list. So the reasons are exactly the suite's real-stack files and nothing else. */
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { sourceFiles } from "../source-files";

export const realStackReasons: Record<string, string> = {
  "accessibility.e2e.ts":
    "three of its scanned routes wait on the live document's connected status, which the Yjs socket alone gives",
  "activity.e2e.ts":
    "pins/unpins and asserts the refetched margin; pins first, then asserts on the server's stored body",
  "address-links.e2e.ts": "asserts in the live spec editor (`/ws/doc`) as well as the Conversation",
  "agent-context-ring.e2e.ts":
    "the ring is drawn from the context frames a session publishes, which the live relay carries, and a frame published after load must reach the open page",
  "agent-list-refilling.e2e.ts":
    "drives the fake Envoy listener's refusal states and asserts the page's reading of them",
  "agent-live-layout.e2e.ts":
    "the header's pin is written to Dispatch and read back from its stored state, and every row opens on a view the relay builds from the session's replay",
  "agent-live-views.e2e.ts":
    "a view that sleeps and comes back is answered with the session's replay, which the live relay alone gives; a reply seeded through Dispatch after load changes the unread count the rail reads, and the view in front writes the read mark that clears it",
  "agent-name-band.e2e.ts":
    "writes the session's two replies, one carrying a title and one carrying none, and then reads the name the server resolves from them (`delivery.ResolveSessionTitles`); the fake registry must drop the session before the page loads, or the roster names it and the read proves nothing",
  "agent-name.e2e.ts":
    "margin comment on the live document, plus the fake registry; lands on the live view, whose frames come from the relay; a registry change after load must reach the open page",
  "agent-rail.e2e.ts":
    "a pin is the viewer's per-agent state written to the server and read back - from the rail row, the Agents row and the live view header, in a second browser context that reloaded nothing, and out of this browser's own old list into what Dispatch stores",
  "agent-shell-command.e2e.ts":
    "the view is built from the session's replay over the relay, and each turn is drawn under the id Dispatch minted for the message it answers, folded with the reply the server stored",
  "agent-skill-completion.e2e.ts":
    "completion reads the session's commands from the replay the live relay carries, and what Send hands over is read back from the fake Envoy",
  "agent-tokens.e2e.ts": "token mint, attribution, privacy between two contexts, revoke",
  "agent-view-cost.e2e.ts":
    "every view opens on a transcript at the stream's limit the relay replays, and the gap row turns on the relay itself: a frame published while a viewer is subscribed reaches the page, and one published to a sleeping view reaches nobody and is kept nowhere",
  "agent-view-settings.e2e.ts":
    "live session settings frames, switch round trips through fake Envoy, `page.reload()` after writes",
  "agent-view.e2e.ts": "every row replays or streams session frames over the live relay",
  "agent-workspace-timing.e2e.ts":
    "times the page against six hundred sessions of the fake registry and a limit-sized transcript the relay replays, both of which a recording would freeze",
  "agents-groups.e2e.ts":
    "the page groups on what the server answers: the asks it holds open for the reader, the event it stamps a session's activity with, and last_seen against the wall clock, which a recording freezes; a row's pin is written and read back in the rail",
  "agents-search.e2e.ts":
    "every row reads the Agents list, which folds a session unseen for ten minutes against the clock, and a recording freezes last_seen",
  "agents-window.e2e.ts":
    "six hundred sessions come from the fake registry, and the one group the page counts all six hundred under, Idle, is their last_seen against the wall clock, which a recording freezes",
  "agents.e2e.ts":
    "sends a BTW message and asserts the exchange; Clear is a write re-read after a reload; needs a session reply delivered live",
  "anchors.e2e.ts": "live document edits with the server's anchor state read back",
  "answers.e2e.ts": "answers and answer changes written, then re-read on other surfaces",
  "approval.e2e.ts":
    "approval currency and staleness are the server's computation over versions, with writes and reloads",
  "architecture-sources.e2e.ts": "fake GitHub import, saves and a reload",
  "architecture.e2e.ts":
    "a status write must move the server-computed bar; the server's import refusal is the assertion",
  "artifact-dry-run.e2e.ts":
    "runs the real `dispatch artifact` with `--dry-run` and without against the server over every text an upload refuses for the text alone, and compares the two answers with what the server stored",
  "artifacts.e2e.ts": "uploads, version compare, document sockets and a 503 refetch",
  "ask-blocks.e2e.ts": "decision answers the server records",
  "ask-concurrent-edit.e2e.ts": "two editors crossing in one `/ws/doc` room",
  "ask-part-references.e2e.ts": "the reference and backlink index the server builds from the write",
  "asked-of-cli.e2e.ts":
    "runs the real `dispatch open-asks` against the server and reads the person it names, which the server's own expression answers, before and after a hand-on made in a browser",
  "asked-of.e2e.ts":
    "hands an ask on and re-reads the write on every surface that draws it; whose Inbox the row sits in is the server's own expression, and each move arrives over the live socket with no reload",
  "attention.e2e.ts":
    "the new card arrives over the live socket; a read-mark write moves under the reader",
  "bare-references.e2e.ts": "opens the spec's live editor and its margin for every assertion",
  "block-references.e2e.ts":
    "uploads, then asserts the server re-resolved the reference; an edit after load must arrive live; a delete after load must arrive live",
  "board.e2e.ts":
    "drag writes a rank, read back after a reload; rank writes; the server's rank rejection is the assertion",
  "broadcast.e2e.ts": "broadcast sends, server-side exclusion, retry and idempotency",
  "broker-approval.e2e.ts":
    "decisions made on the real broker, with sign-in and cross-origin refusals",
  "btw.e2e.ts": "delivery modes and sends asserted against the fake Envoy",
  "build-typing.e2e.ts":
    "its row types into the live document editor and reads back the markdown the server stored",
  "claim-refilling.e2e.ts": "the claim's lapse is the server's judgement against the agent list",
  "claim-unresponsive.e2e.ts":
    "unresponsive, takeable and a second agent's refusal are server decisions",
  "claim.e2e.ts":
    "a claim is taken, refused and released by the server, and the page reads back what it decided",
  "close-withdraws-asks.e2e.ts":
    "close withdraws asks server-side, then reopen and version history are re-read",
  "closed-issue-posting.e2e.ts": "posts on a closed issue and asserts the server accepted them",
  "code-line-replace.e2e.ts": "typing in the live document editor",
  "collab-cursor.e2e.ts": "collaborator cursors over `/ws/doc`",
  "collaborators.e2e.ts": "Legion's record of the issue and a role mention delivered",
  "compose-wait.e2e.ts": "anchors settled by the server, live document edits by a second writer",
  "composer-body-cap.e2e.ts":
    "the server's refusal or acceptance of a body length is the assertion",
  "conversation.e2e.ts":
    "names resolve from the live registry; an edit after load arrives live; the prefilled mention is sent and checked",
  "coverage.e2e.ts": "coverage flags are the server's computation, cleared by a write",
  "create-document-refusals.e2e.ts":
    "every row reads a refusal: the taken title the control checks against the owner's own list, the role slug and the duplicate the server refuses in its own words, and the closed issue's one sentence; each then reads the issue's documents again to prove nothing was written",
  "create-document.e2e.ts":
    "makes a document and then reads its own write - the versions it holds, the list it is listed in and the line typed into its live editor after a reload; the double press is answered by the server's idempotency key",
  "create-issue-decision-claim.e2e.ts":
    "the server's search answers the typed title, and the answered ask it lists is its ranking",
  "create-issue-related.e2e.ts": "the server's similar-issue search answers the typed title",
  "credential-expired.e2e.ts":
    "a Dismiss is a write the server relays to the broker, and the reload after it reads the list the broker kept; an expired machine login's record is the one the broker answers for its typed code",
  "decision-records.e2e.ts":
    'Keep and Change are writes, and "out of date" is the server\'s judgement',
  "deep-links.e2e.ts": "document landings need the live room and server-settled anchored marks",
  "delivery-groups.e2e.ts": "grouping and the window's counts are the server's aggregation",
  "delivery-live.e2e.ts": "`sql` writes delivered as live frames",
  "delivery-queued.e2e.ts":
    "a queued attempt is what Dispatch stores from the fake Envoy's answer to a send for a stopped session, read back on a message, a mention and a broadcast; a message to a session no store holds is queued by the server's own publish",
  "delivery.e2e.ts":
    "facet counts come from the server; a reconcile error must arrive from the server mid-gesture; the title says it: the server narrows",
  "doc-reload-line.e2e.ts": "the read-only admission is decided at socket open",
  "doc.e2e.ts": "every row lives in the live document room, its connections and versions",
  "document-and-comment-read-alike.e2e.ts": "each row asserts inside the live spec editor",
  "document-table.e2e.ts":
    "the table is drawn in the live spec editor, and its width is read off the page; a full-lane row, since the pull-request lane's budget is full",
  "document-way-back.e2e.ts":
    "a correction and two removals written and then re-read on the open page, the issue's list and its Activity; the refused removal is the server's judgement that the document holds writing, which only a settled version makes true",
  "document.e2e.ts": "collaboration, uploads, marks, and the live connection dot",
  "download-names.e2e.ts":
    "the server computes each download's Content-Disposition, the name the browser saves, and its Cache-Control; the rows write a version and then download again, since an older version's name changes only once a newer one is written",
  "editor-paste.e2e.ts": "pastes into the live editor, read back after a reload",
  "email-links.e2e.ts": "asserts in the live editor before the past version",
  "failed-room.e2e.ts": "a document room that fails and recovers",
  "followers.e2e.ts": "follower and subscriber writes change what the server delivers",
  "foot-sweep.e2e.ts":
    "the floats are a write Dispatch refuses and the builds every live process serves, and each page's scrollers reach the foot only with what the server holds: the review corpus, a margin of asks, a transcript the relay replays and a long Inbox document",
  "gated-step-approvals.e2e.ts":
    "gate state is the server's computation over versions; server-computed gate state; the write answers both steps server-side",
  "github-checks.e2e.ts": "the checks pill is the server's evaluation of fake GitHub runs",
  "going-agent-answer.e2e.ts":
    "every row reads what the server's agent process made of the fake writing model's turns: a short answer that wrote nothing, steps and links streamed as the run's frames, and a chart the server counts over its own read",
  "going-agent-background.e2e.ts":
    "a Stop and an Esc are the server's stop of a run whose model call the fake records its caller leaving, the chip and the Inbox read a run and a plan the server keeps going with the bar closed, and a wait on the fake's 429 is the server's agent waiting out the time it names",
  "going-agent-documents.e2e.ts":
    "each plan is the fake writing model's, run by the server on a claimed issue's spec, and the rows read back the suggestion, the message and the spec's text the server stored",
  "going-agent-fast-tier.e2e.ts":
    "the line on top and the hits are the server's search and the fake decision model's answer, counted by the fakes, and a run of a held issue's words is read back from the session's and the issue's messages",
  "going-agent-legion.e2e.ts":
    "the hand-off is a plan the server runs as the person, read back from the issue and its event log, and the new issue is the one the server files with its route and no message",
  "going-agent-place.e2e.ts":
    "the conversation kept at the side is a run of the server's agent process, and the context a click names is read from the call the fake writing model received",
  "going-agent-plan.e2e.ts":
    "each plan is the fake writing model's proposal, which the server reads against the items each page shows, runs once approved, and waits on again where another person changed an item",
  "going-agent-smoke.e2e.ts":
    "the run is the server's agent process calling the fake writing model, and its read is the server's route answered as the person",
  "going-agent-undo.e2e.ts":
    "each Undo is the server writing back, closing and rejecting what a run it ran changed, read back from the issues and comments it stored and another person's later write",
  "going-answer-cancel.e2e.ts":
    "its claim is the cancel the server makes of a run its author typed past, counted as the abandoned reply of the fake writing model the server streams from",
  "going-answer-safety.e2e.ts":
    "the prose it reads is what the server's filter left of the fake writing model's reply, and the links are the item frames the server's stream carries",
  "going-answer.e2e.ts":
    "every row reads an answer the server streams from the fake writing and decision models, cut, changed and linked by the server, and counts those models' calls",
  "going-bar.e2e.ts":
    "every row types into the bar and reads what the index and the recent-items list answer, and one writes in the live document editor",
  "going-bar.visual.e2e.ts":
    "it compares each state of the command bar, reached through runs the server's agent process makes of the fake models, against a committed baseline inside the pinned Playwright image, which is its own project",
  "going-blocks.e2e.ts":
    "each block is filled by the server's own read of a seeded fixture, drawn by the server's display rule and record, and replayed from the run's stored frames",
  "going-key-forms.e2e.ts":
    "each form of a key is resolved by the server, and the row reads the rows it answers",
  "going-operators.e2e.ts": "each operator form and each chip narrows a list the server answers",
  "going-unconfigured.e2e.ts":
    "its claim is the capability the server reports with nothing configured, and that the bar asks it for no answer",
  "graph-store.e2e.ts":
    "both rows read the node and tuple store back through the server's own reads over a real database: one applies a supertag migration under an open editor and reads the version the live document room admits after it, and the other reads one person's page, whose rows are the authored_by and delivered_to tuples the server wrote as those comments were posted and delivered",
  "handoffs.e2e.ts": "needs the live frame",
  "heavy-bodies.e2e.ts":
    "its claim is a wall-clock time, so it runs one row at a time in the -alone projects and in no other",
  "heavy-streamed-turn.e2e.ts": "a long turn streaming over the live relay",
  "held-sends.e2e.ts": "sends refused by the server and held across pages",
  "hover-preview.e2e.ts":
    "the row it keeps is a phone gesture read in the iphone configuration, which no stub project repeats",
  "inbox-approval-message.e2e.ts":
    "the reading pane draws the document under review from its live room",
  "inbox-cli.e2e.ts": "runs `dispatch inbox` against the server and compares it with the page",
  "inbox-compose.e2e.ts":
    "each send is a write the server delivers through the fake listener, and the outcomes it draws are the server's own deliveries, its broadcast's exclusions and its recorder's queued envelope, which only a live server makes",
  "inbox-decline.e2e.ts":
    "every decline is a write the server takes and the surfaces re-read; the kind it refuses to decline is the server's; the note's bound is the route's",
  "inbox-dismiss.e2e.ts": "dismiss and restore writes, bulk requests, refusals and reloads",
  "inbox-drawer.e2e.ts": "answers an ask in the drawer",
  "inbox-mark-all.e2e.ts": "mark-all is a server write, including its refusal",
  "inbox-pane-scroll.e2e.ts":
    "every row draws the document in its live room; another session's edit, a reply and an event committed elsewhere must reach the open page, and a resumed socket's gap must refresh the reads it holds; an approval row reads the version the server names latest against the approval it is marked against",
  "inbox-quoted-range.e2e.ts":
    "the pane draws each document from its live room with the comment's mark lit in it, and the anchor the server orphans when another session deletes the quoted words is what the pane falls back to",
  "inbox-range-select.e2e.ts":
    "each range ends in a dismiss, a restore or a snooze the server takes and the list reads again; a thread arrives live inside a run, and another tab's dismiss reaches the open page",
  "inbox-read-state.e2e.ts": "reading writes the read mark and the row is re-read",
  "inbox-reading-pane.e2e.ts":
    "the answer is a write; approval is the server's computation; the withdrawal is the server's",
  "inbox-stability.e2e.ts":
    "rows move because writes land elsewhere and arrive live under the reader's hand",
  "inbox-thread-order.e2e.ts":
    "the test seeds comment, message and ask replies and read marks on the server, then drives the Inbox over its live thread list and reply reads, which no committed recording holds",
  "inbox-thread-pane.e2e.ts":
    "opens the document's live room; the reply is delivered and re-read; the session's turn comes from the relay",
  "inbox-threads.e2e.ts":
    "the drawer's own bar is read after a navigation cancels the first agents read, which a recording answers with the cancelled entry",
  "inbox-view.e2e.ts": "a priority write must arrive live",
  "inbox.e2e.ts":
    "writes a reply and re-reads the thread; live event feed; lands in the document's live room",
  "issue-page-g.e2e.ts":
    "the rows draw what the server stored and indexed - a document's blocks, the decisions read, a result, the one batched read of names - on the new page the reader's stored preference turns on",
  "issue-page-g-view.e2e.ts":
    "its rows seed long planner replies through the server, three of them taller than the view, and read where the drawn page lays them out as it jumps, on the new page the reader's stored preference turns on",
  "issue-page-look.e2e.ts":
    "its rows read the Dispatch server's content type for the font file, its /THIRD_PARTY_NOTICES.txt, and the issue.page preference under a real sign-in",
  "issue-page-switch.e2e.ts":
    "the setting is kept under the login the server's sign-in names, and one row signs a second login in on the same context to read that it holds none; one row reads the server's 404 for a key it does not hold",
  "issue-page-i.e2e.ts": "the server's reads fold the outline; read marks and typed words persist",
  "issue-page-q.e2e.ts": "the server's decisions read sorts the view; a sent Change is re-read",
  "issue-page-k.e2e.ts": "the view orders the plan's blocks and needs the server stored",
  "issue-page-v.e2e.ts":
    "the rows record and withdraw results and file a child through the server, and the view draws its coverage and results reads",
  "issues-table.e2e.ts":
    "every row writes and then reads its own write: parents, ranks, epics and merges patched through the API and read back through `getIssue`, plus a refused write retried from the store and an interrupted action finished after a reload",
  "issue-page-d.e2e.ts":
    "each row signs in for real and turns the new page on through that login's stored preference, and the view row's counts are the server's coverage, results and block reads of the seeded issue",
  "issue-page-h.e2e.ts":
    "the seed's approvals, claim, blockers and pins are the server's own, and one row writes each control's value through Dispatch and reads it back after a reload",
  "issue-page-p.e2e.ts":
    "each row writes the header's issue, its questions and its approval requests through the server and reads back what the header's controls write: the title, the status, the priority, the pin and an approval",
  "issue.e2e.ts":
    "asserts the fake Envoy's state across resets; status writes re-read; writes persisted and re-read",
  "judged-grant.e2e.ts":
    "the two grants it reads are written into the fake broker and the page is asserted against what the server lists back",
  "keyboard-agents-picker.e2e.ts":
    "each asserts where a send, reply, retry or upload was addressed, and the server's refusals",
  "keyboard-agents-pin.e2e.ts": "sends, uploads and read marks in flight across the pin",
  "keyboard-agents.e2e.ts":
    "the upload's target is the server's record; upload and send against the server; the delivered mention is the assertion",
  "keyboard-document.e2e.ts": "comments made from the live document editor",
  "keyboard-inbox.e2e.ts": "snooze write; server refusal; server refusals",
  "keyboard-issue.e2e.ts":
    "writes a priority and a pin, then reloads; the server's refusal; asserts what was written",
  "keyboard-palette.e2e.ts":
    "the action is a write; the server's search answer; the server's search hits",
  "keyboard-session-pickers.e2e.ts": "the switch is sent to the live session and its answer read",
  "keyboard.e2e.ts": "creates an issue and opens what the API returned; status and rank writes",
  "keyed-send.e2e.ts": "idempotency keys and one delivery proved against the server",
  "keyed-writes.e2e.ts": "idempotency keys, 409 KEY_IN_FLIGHT, reload resumption, sign-out races",
  "labels-escape-focus.e2e.ts":
    "the close commits a label write and the row waits for the server's answer to reach the header before it reads focus again",
  "labels.e2e.ts":
    "label writes and a server-filtered list; writes labels, then reloads and measures",
  "legion.e2e.ts":
    "the Settings page's Legion daemon field: naming a project's daemon, refusing a state URL that is not a daemon's in the server's own words, and removing it",
  "live-socket.e2e.ts": "the `/ws/live` socket's own behaviour",
  "live.e2e.ts": "live delivery of writes made after the page loaded",
  "machine-login.e2e.ts": "device grants decided on the real broker",
  "machine-logins-person-pod.e2e.ts":
    "the machine logins it reads are written into the fake broker and the page is asserted against what the server relays back",
  "machines.e2e.ts":
    "the draw and drawing-age rows read the wall clock against last_seen, which a recording freezes",
  "margin-composer-hold.e2e.ts": "live document margin with sends out and server refusals",
  "margin-kind-switch.e2e.ts": "two readers in one live document room",
  "margin-order.e2e.ts": "the margin sits on the live document room",
  "margin-thread-reply.e2e.ts": "margin replies in flight with server refusals",
  "margin.e2e.ts": "two contexts, live document marks, suggestion accepts",
  "mention-composer.e2e.ts": "delivery through the fake Envoy and the listener's own refusals",
  "mention-reference.e2e.ts":
    "each row sends a comment and reads the stored record back - the party set the server reads out of the body, its delivery rows and the frames the fake Envoy listener took - and the refusals are the server's own",
  "mermaid.e2e.ts":
    "the edit lands and is re-read; each draws the diagram inside the live document editor",
  "message-agent.e2e.ts": "mention targets posted and their delivery failures",
  "nav.e2e.ts":
    "the sidebar's badges are counts the server computes over the issues and asks the row seeds, and the row asserts the exact set of requests the page makes of that server",
  "nested-directive.e2e.ts":
    "its claim is a wall-clock time, so it runs one row at a time in chromium-alone and in no other",
  "offline-edits.e2e.ts": "document transport, IndexedDB recovery and read-only admissions",
  "overlapping-marks.e2e.ts": "two readers' marks and the server's anchor refresh",
  "parent-status-choice.e2e.ts":
    "each question is the server's dry run of a status change, which the row holds against its own call of that dry run, and each choice is read back from the issues the server wrote",
  "parse-count.e2e.ts":
    "every row counts what the browser parsed while the page drew a text the live server stored, which is the whole claim: a recording would answer the trees a recording holds rather than the trees this server sends, and its first row seeds the texts the rest of the file counts over, which only a live server does",
  "paste-recovery.e2e.ts": "pastes into the live document",
  "phone-conversation.e2e.ts":
    "sends held, refused and retried, and read marks written from a thread",
  "phone-landing.e2e.ts": "each row holds a conversation read open and continues it to a server",
  "phone.e2e.ts":
    "the trap is asserted while a send is out; asserts the project document's live editor content",
  "picture-link-click.e2e.ts": "the link is clicked inside the live document editor",
  "pictures.e2e.ts": "pastes and uploads, with the live editor and stored markdown read back",
  "pinned-review-events.e2e.ts":
    "the server writes each review's event with the document and version it reviewed, and the Pinned tab reads the pins back from the reader's stored issue state",
  "pipeline.e2e.ts": "`sql`-seeded pipeline state the server aggregates",
  "plain-http-origin.e2e.ts": "types into the live document over the plain-HTTP origin",
  "plain-http-proxy.e2e.ts": "counts the live socket upstream of a real proxy",
  "popover-escape.e2e.ts":
    "the command bar's own search reads `/api/v1/search`, and the inbox peek lists the asks the server holds for the reader",
  "polish.e2e.ts": "opens the margin ask composer on the live document",
  "post-corrections.e2e.ts":
    "each mark is the server's record of an edit or a delete, written through the API and then read back on four pages",
  "prefix-links.e2e.ts": "`sql`-forged id twins and the server's short-id resolution",
  "priorities.e2e.ts":
    "every row reads what the server decides about a priority: the two faults are its own queries over statuses and the `advances` tuples, a priority a child inherits is its walk down the parent chain, each write is read back out of the store after a reload, the margin is the history the server answers, the rail's count falls under an open page with no reload, and another person's write of a priority reaches that open page as the server's event",
  "progress.e2e.ts":
    "it asserts the progress the server computes over an issue's children before it opens a page",
  "project-default-assignee.e2e.ts":
    "which person a question reaches is the server's own expression over three tables, and each of the two writes that move it must reach the open Inboxes, issue page and document page over the live socket with no reload",
  "project.e2e.ts": "the reference closure is the server's graph walk",
  "reading-agents.e2e.ts":
    "the Agents rows write a message and a session's reply and read back what the server stored and threaded, for a session the fake registry lists, and the live rows open on a view the relay builds from the session's replay; every key and address reads the title the server holds for its issue",
  "reading-answers.e2e.ts":
    "every row writes a record through the API and reads it back on a page the server builds from that write - the Answers rows are its `/me/answers` over the asks alice answered and replied on, the Reply thread is its `/me/replies` - and each key, address and party draws with the title and name the server's issue summaries and agent registry answer",
  "reading-broadcasts.e2e.ts":
    "each row writes a broadcast or a recipient's reply through the API and reads it back on the broadcast's page, the Broadcasts list or the Agents page; the issue titles and the session name those texts draw come from the server's summaries and the fake listener's registry, and the send row reads the strip the page keeps after Dispatch refuses the send",
  "reading-conversation.e2e.ts":
    "each row writes a record and then reads its own write, as the server resolves it: the bare key and the address read as the titles of issues the server holds, the party as the name of a session in the fake registry, and the decision is the server's reading of decisions.md; the Activity row pins an event and reads it back in the margin",
  "reading-documents.e2e.ts":
    "each row writes a record through the API and reads it back in the page, where a key and an address read as the titles the server answers for them, a decision card shows where the server's reading of decisions.md links a spec block, and a pinned card is the reader's pin written to the server and read back from its stored state",
  "reading-inbox-asks.e2e.ts":
    "the server reads each stored question, option, answer, earlier wording and resolution reason into the tree the card draws, resolves each reference's title and the live session's name, and decides which closed asks the Inbox lists as Reply rows",
  "reading-inbox-threads.e2e.ts":
    "each row writes a record through the API and reads it back in the Inbox: the server lists the Reply rows, builds the approval's question around the summary, and answers each reference's title and the session's name as they are now",
  "reading-pages.e2e.ts":
    "each row reads a text the server stored and resolves - a component's prose that the source sync read from the fake GitHub, a priority's description and an issue's reason for touching no component written through the API, and the comments a person wrote, which their page lists from the authored_by tuples the server wrote - and the server decides what each bare key, address, `#id` and party in it reads as, which a recording would freeze at the state it was recorded in",
  "reading-references.e2e.ts":
    "each row writes a record through the API and reads it on another record's surface: a card and the hover card read their target as the server stores it, and the palette's hits are the server's ranking and its ts_headline snippet",
  "recipients-claim.e2e.ts": "claims and routes the server computes, with live card updates",
  "reference-cards.e2e.ts": "opens the spec's live editor and its margin thread",
  "reference-kinds.e2e.ts":
    "each pick is read back from the stored record, whose text and resolved name the server writes, and the party rows drive the fake registry and the fake Envoy listener",
  "reference-naming.e2e.ts":
    "a bare address reads as its target's current name, which is the server's own resolution of the reference, re-read after the write that names it",
  "reference-picker.e2e.ts":
    "the picker's rows come from the server's search and its registry read, and the row that reaches another project's node is that search answering across projects",
  "reference-titles.e2e.ts": "asserts drawn titles inside the live editor",
  "references.e2e.ts": "the backlink index the server rebuilds after each write",
  "refetch-budget.e2e.ts": "writes after load, counted reads and the server's event feed",
  "refresh-freshness.e2e.ts": "writes after load must reach the open page within 2 s",
  "result-commit.e2e.ts": "the result line is read in the document margin's Pinned tab",
  "search-tiers.e2e.ts":
    "its claim is the number of embeddings the server asks the fake embedder for, counted on the server's own calls",
  "search.e2e.ts": "the server's search hits; the server's answer for the query",
  "settings.e2e.ts": "project defaults and architecture sources saved, refused and re-read",
  "shell.e2e.ts": "the server must revoke the session",
  "signins.e2e.ts": "the broker's machine list and a Revoke decided there",
  "smoke.e2e.ts":
    "the reader nobody signed in, where the stubbed layer's page is always signed in because its recording answers /auth/whoami",
  "spec-form.e2e.ts":
    "the server's refusal of an approval for the form of The Spec is the assertion, read through the real `dispatch` command and the page",
  "spec-suggestion-decoration.e2e.ts": "reads the decoration's DOM inside the live editor",
  "steps.e2e.ts":
    "the attempt is the server's count of the daemon's writes, and a start written twice keeps the server's first",
  "stored-text-reading.e2e.ts":
    "each row reads a body the live server stored and drew as its own tree, and the server's reading is what the row compares against the browser's: a recording would answer a tree recorded elsewhere rather than the one this server sends for those bytes",
  "table-controls-interactions.e2e.ts":
    "seeds enough live rows to fill and scroll the lists and their pickers, then checks focus and layout as writes, held reads, and live updates change the rows and controls the reader can reach",
  "table-controls.e2e.ts":
    "the Agents page folds a session by its last_seen against the clock and the Delivery page reads a window of dates, both of which a recording freezes; the rest count seeded rows against each other - a filter's count beside each of its values, the number waiting on the reader, the pager's total - and write before they read: a column resize, a reorder and a visibility kept for the reader, a Board disclosure and an Artifacts narrowing read back after a reload, and Mark all read",
  "task-items.e2e.ts": "asserts inside the live document editor",
  "text-typed-blocks.e2e.ts": "the live document editor, including typing a new option",
  "threads-order.e2e.ts":
    "two live documents, each with its own room; the margin sits on the live document; the reading pane draws the anchored comment thread inside its document's live room, which the stub layer does not serve",
  "threads.e2e.ts":
    "replies, resolve and reopen, edits, retractions and suggestion accepts, all server writes",
  "typed-block-content-rule.e2e.ts": "pastes into the live document editor",
  "typed-blocks.e2e.ts": "asserts inside the live project-document editor",
  "verification.e2e.ts":
    "opens the document's live room; where a result's commit stands is the server's comparison with the PR head",
  "visual.e2e.ts":
    "it compares a page against a committed baseline inside the pinned Playwright image, which is its own pair of projects",
  "visual-guard.e2e.ts":
    "the writes the guard must stop go to the real API and the live document room, and a second page reads the server back",
  "workspace.e2e.ts": "it asserts the counts and the titles the server groups a workspace into",
  "writer-spelling.e2e.ts": "asserts the readings inside the live document editor",
  "writes.e2e.ts":
    "a failed pin's retry, one comment from a double Submit, and a pin removed from Pinned",
  "writing-surfaces.e2e.ts":
    "it walks every covered writing box, the document's live editor and the agent live conversation among them, but the ones whose answer goes by the bus (`BUS_BOXES`), which answer-parties.bus.e2e.ts walks, and each delivering box's row is read back from the write the server stored and the frame the fake Envoy listener took",
};

/** The directories under `e2e/` that hold no spec file: `node_modules`, as Playwright's own
 *  default ignores it, and the outputs of a browser run (`outputDir: "test-results"` in
 *  e2e/playwright.config.ts, and the HTML report), which hold traces, videos and screenshots.
 *  `specFiles` of e2e/no-browser-rows.ts skips `node_modules` and `test-results` for the same
 *  reason. The walk below runs as this module loads, so this set stands above it. */
const skippedDirectories = new Set(["node_modules", "playwright-report", "test-results"]);

// A listing names a file relative to `e2e/`, so the walk starts there. The headers' reasons
// come after the list's entries.
Object.assign(
  realStackReasons,
  headerReasons(fileURLToPath(new URL("..", import.meta.url)), realStackReasons)
);

/** The reasons that the real-stack spec files under `directory` give in their own headers. Each
 *  key is a file's path relative to `directory`, with `/` separators. A file gives a reason when
 *  all of these are true:
 *
 *  - Its name ends in `.e2e.ts`, but not in `.stub.e2e.ts` or `.multiprocess.e2e.ts`.
 *  - `listed` does not name it.
 *  - A `/**` comment starts at its first byte.
 *
 *  The walk goes down every directory but `skippedDirectories`. */
export function headerReasons(
  directory: string,
  listed: Readonly<Record<string, string>>
): Record<string, string> {
  const files = sourceFiles(directory, {
    directory: (name) => !skippedDirectories.has(name),
    file: (name) =>
      name.endsWith(".e2e.ts") &&
      !name.endsWith(".stub.e2e.ts") &&
      !name.endsWith(".multiprocess.e2e.ts"),
  });
  const reasons: Record<string, string> = {};
  for (const file of files) {
    if (listed[file] !== undefined) continue;
    // This is the rule of `stubReason` in e2e/tools/row-map.ts, which reads a stub file's header.
    // It is a second copy, and not an import, because row-map.ts keeps its import line of this
    // module unchanged. A change to the rule is made in both copies.
    const header = /^\/\*\*([\s\S]*?)\*\//.exec(readFileSync(join(directory, file), "utf8"));
    if (header === null) continue;
    reasons[file] = header[1]
      .split("\n")
      .map((line) => line.replace(/^\s*\*? ?/, "").trimEnd())
      .join(" ")
      .replace(/\s+/g, " ")
      .trim();
  }
  return reasons;
}
