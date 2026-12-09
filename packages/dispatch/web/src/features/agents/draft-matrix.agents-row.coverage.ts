/**
 * The draft matrix's coverage list, Agents row (INFRA-1503): each composer census item that
 * `draft-matrix.agents-row.test.tsx` answers for, held to one of its tests or to one of the
 * numbered reasons below, as `__tests__/composer-census/coverage.ts` says.
 */
import { answers, type CoverageEntry, cells } from "../../__tests__/composer-census/coverage";

/** The host as the matrix file's titles name it. */
const HOST = "Agents row";

/** The numbered reasons, said here alone, which the matrix file's header points to. */
const REASONS = {
  1: "1. The Agents page has no thread view and no Back of its own; the row's composer stays on the page.",
  2: "2. Elsewhere needs a held refusal; the typed version is the unmount row.",
  3: "3. The row's composer has no anchor, so it draws no Close (asserted absent below).",
  4: "4. A row draws its details, and the composer in them, from the first time the reader opens it (`opened`, from `openedRows`, which only gains rows), so that conditional starts the mount and never ends one.",
  5: "5. A row the reader has opened stays mounted, hidden, when its group is folded, the filters leave it out, or the window scrolls past it (`keptAside`, the row's `hidden`), in the same parent under the same key, so nothing its composer holds moves.",
  6: "6. A session that leaves the live list takes its row with it, and a page with no session lists none (`isPending`, `isError`, an empty list); the row drawn when the session is back is the one the page-left row's return draws, at the same session's send name.",
  7: "7. The windowed list draws a group's heading for an item of kind `group` and a row for one of kind `row` (`renderItem`), and each item's kind is fixed where `items` builds it under a key of its own (`group:<name>` or the session), so no row is ever drawn as a heading in its place.",
  8: "8. The layout changes one thing in a row: from `md` its directory shows the path's last segment and below it the whole path (`mdViewport`). The row, its details and its composer are drawn the same at every width, so a phone makes the rows above as they are. The app shell's forms are the sign-in file's.",
  9: "9. A refused or stopped reply is never kept away from the field, so Cancel reply takes nothing of it to the row's own address for Use it here: the field holds it there as it does on Message B in the row above, with Send saying its message is no longer listed (`elsewhere`), and Discard draft beside its note.",
  10: "10. Inbox Compose draws this composer for one recipient and writes a new message, not a reply. ComposeDialog.test.tsx drives no recipients, one recipient, two recipients, and back. The dialog keeps the text and its refused sends across those changes, and the recipient picker holds while a send is out. It retries an unchanged unconfirmed request under its own key. Either Discard prompt drops only the dialog's own sends. A fresh dialog stays independent of a resumed direct refusal, which the session row shows with Retry and Discard.",
  11: "11. The Agents row and the Inbox's thread box pass no `hostDraft`, so their composers keep their drafts under their send names as before; only the Inbox's compose dialog passes it (10).",
  12: "12. The compose dialog stands over the Inbox, outside its list and its loading line and error (`Inbox`), and mounts only while it is open (`composing`). Its one-recipient composer and held-send behavior are covered by (10).",
  13: "13. Only the Inbox dialog supplies `hostIssue`. It holds the address across recipient changes; ComposeDialog.test.tsx reads the carried address and draft from one recipient to two and back, then clears the issue.",
  14: "14. The reads that place a row in its group hold the list only before its first draw on each mount of the page (`groupingHeld`, from `useGroupingHold`), while either has its first fetch since the mount out, a refetch of an answer the cache kept from an earlier visit included, and the agent list has not answered or has answered with rows: once each has answered, failed for good, paused or fetched nothing because its kept answer is fresh, once the agent list has answered with no rows (current, refilling or failed), or once 2 s pass, the hold does not start again while the page stays mounted, so no row, and no composer in it, is drawn while it holds. AgentsPage.test.tsx keeps a row's draft when a first count read the network paused goes on after the rows drew, keeps the draft and the selection through a count read asked again after it failed, and keeps the page drawn when an agent joins a list that answered with none while the count read is out.",
} as const;

export const coverage: readonly CoverageEntry[] = [
  ...answers(
    "AgentMessageComposer | AgentMessageComposer <MentionComposer mutationKey={sendKey}> | address prop | mutationKey={sendKey}",
    {
      row: `${HOST} · Close, then Discard draft? · cannot make: the row's composer draws no Close`,
    },
    { reason: REASONS[1] },
    { reason: REASONS[3] },
    { reason: REASONS[6] }
  ),
  ...answers(
    "AgentMessageComposer | AgentMessageComposer <MentionComposer mutationKey={sendKey}> | address prop | ownMoves={commits}",
    cells(`${HOST} · Agents pick`)
  ),
  ...answers(
    "AgentMessageComposer | AgentMessageComposer <MentionComposer mutationKey={sendKey}> | address prop | owner={composerOwner}",
    cells(`${HOST} · Agents pick`)
  ),
  ...answers(
    "AgentMessageComposer | AgentMessageComposer <MentionComposer mutationKey={sendKey}> | address prop | replyTo={replyTo?.target ?? null}",
    cells(`${HOST} · Reply on another message, then back`),
    cells(`${HOST} · host moves it over a refusal (elsewhere), then back`, ["refused", "stopped"]),
    {
      row: `${HOST} · typed while a refusal is held elsewhere, then the composer unmounts · refused`,
    },
    cells(`${HOST} · Cancel reply`),
    cells(`${HOST} · Escape over a reply`),
    cells(`${HOST} · Escape over a message, then Discard`),
    cells(`${HOST} · the message replied to leaves the list`),
    cells(`${HOST} · the message replied to leaves the list, then Cancel reply`, ["typed"]),
    { reason: REASONS[2] },
    { reason: REASONS[9] }
  ),
  ...answers(
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the key holds the expression's own source text, whose template literal this is.
    "AgentMessageComposer | AgentMessageComposer <MentionComposer mutationKey={sendKey}> | address prop | seedMentions={ useDirectChannel ? undefined : [{ target: `session:${agent.session_id}`, title: agent.title || agent.session_id }] }",
    cells(`${HOST} · Agents pick`)
  ),
  ...answers(
    "AgentRowDetails | AgentMessageComposer | conditional | <div hidden={!expanded}>",
    cells(`${HOST} · row collapsed by the host, then opened`)
  ),
  ...answers("AgentRowDetails | AgentMessageComposer | address prop | agent={agent}", {
    reason: REASONS[6],
  }),
  ...answers(
    "AgentRowDetails | AgentMessageComposer | address prop | replyTo={replyTo}",
    cells(`${HOST} · Reply on another message, then back`),
    cells(`${HOST} · Cancel reply`)
  ),
  ...answers("AgentRowDetails | AgentMessageComposer | address prop | sendKey={sendKey}", {
    reason: REASONS[6],
  }),
  ...answers("AgentRow | AgentRowDetails | conditional | (opened) ? …", { reason: REASONS[4] }),
  ...answers("AgentRow | AgentRowDetails | conditional | <article hidden={hidden}>", {
    reason: REASONS[5],
  }),
  ...answers("AgentRow | AgentRowDetails | address prop | agent={agent}", { reason: REASONS[6] }),
  ...answers(
    "AgentRow | AgentRowDetails | address prop | expanded={expanded}",
    cells(`${HOST} · row collapsed by the host, then opened`)
  ),
  ...answers(
    "AgentRow | AgentRowDetails | address prop | replyTo={replyTo}",
    cells(`${HOST} · Reply on another message, then back`)
  ),
  ...answers(
    "AgentsPage | AgentRow | key | <AgentRow key={agent.session_id}>",
    { reason: REASONS[5] },
    { reason: REASONS[6] }
  ),
  ...answers("AgentsPage | AgentRow | key | <li key={agent.session_id}>", { reason: REASONS[5] }),
  ...answers("AgentsPage | AgentRow | conditional | <li hidden>", { reason: REASONS[5] }),
  ...answers(
    "AgentsPage | AgentRow | conditional | drawn by grouped[group] .filter((agent) => kept.has(agent.session_id) && !(shown[group] && matches(agent, group))) .map(…)",
    { reason: REASONS[5] },
    { reason: REASONS[6] }
  ),
  ...answers("AgentsPage | AgentRow | conditional | drawn by AGENT_GROUPS.flatMap(…)", {
    reason: REASONS[5],
  }),
  ...answers("AgentsPage | AgentRow | conditional | !(agents.length === 0) ? …", {
    reason: REASONS[6],
  }),
  ...answers(
    "AgentsPage | AgentRow | early return | if (isPending || groupingHeld) return …",
    { reason: REASONS[6] },
    { reason: REASONS[14] }
  ),
  ...answers(
    "AgentsPage | AgentRow | early return | if (isError && agents.length === 0 && !refilling) return …",
    { reason: REASONS[6] }
  ),
  ...answers('AgentsPage | AgentRow | conditional | !(item.kind === "group") ? …', {
    reason: REASONS[7],
  }),
  ...answers("WindowedList | AgentRow | key | <li key={item.key}>", { reason: REASONS[7] }),
  ...answers("WindowedList | AgentRow | early return | if (item === undefined) return …", {
    reason: REASONS[5],
  }),
  ...answers("WindowedList | AgentRow | conditional | drawn by list.drawn.flatMap(…)", {
    reason: REASONS[5],
  }),
  ...answers("AgentsPage | AgentRow | address prop | agent={agent}", { reason: REASONS[6] }),
  ...answers(
    "AgentsPage | AgentRow | address prop | expanded={expandedRows.has(agent.session_id)}",
    cells(`${HOST} · row collapsed by the host, then opened`)
  ),
  ...answers("AgentsPage | AgentRow | address prop | hidden={hidden}", { reason: REASONS[5] }),
  ...answers("AgentsPage | AgentRow | address prop | opened={openedRows.has(agent.session_id)}", {
    reason: REASONS[4],
  }),
  ...answers(
    'AppShell | AgentsPage | route | <Route path="/agents">',
    cells(`${HOST} · the Agents page left, then back`)
  ),
  ...answers("AgentsPage | AgentRow | form | mdViewport={mdViewport}", { reason: REASONS[8] }),
  ...answers("AgentRow | - | form | (mdViewport) ? …", { reason: REASONS[8] }),
  ...answers(
    "AgentMessageComposer | AgentMessageComposer <MentionComposer mutationKey={sendKey}> | lifetime | <MentionComposer mutationKey={sendKey}>",
    cells(`${HOST} · the page reloaded, then back`)
  ),
  ...answers(
    "AgentMessageComposer | AgentMessageComposer <MentionComposer mutationKey={sendKey}> | address prop | hostDraft={keptDraft}",
    { reason: REASONS[11] }
  ),
  ...answers("ComposeDialog | AgentMessageComposer | key | <AgentMessageComposer key={one}>", {
    reason: REASONS[10],
  }),
  ...answers(
    "ComposeDialog | AgentMessageComposer | conditional | if (one !== undefined && oneAgent !== undefined)",
    { reason: REASONS[10] }
  ),
  ...answers(
    "ComposeDialog | AgentMessageComposer | conditional | else of if (recipients.length === 0)",
    { reason: REASONS[10] }
  ),
  ...answers("ComposeDialog | AgentMessageComposer | address prop | agent={oneAgent}", {
    reason: REASONS[10],
  }),
  ...answers("ComposeDialog | AgentMessageComposer | address prop | hostDraft={hostDraft}", {
    reason: REASONS[10],
  }),
  ...answers(
    "ComposeDialog | AgentMessageComposer | address prop | hostIssue={{ key: issueKey, onPick: pickIssue }}",
    { reason: REASONS[13] }
  ),
  ...answers("ComposeDialog | AgentMessageComposer | address prop | replyTo={null}", {
    reason: REASONS[10],
  }),
  ...answers("ComposeDialog | AgentMessageComposer | address prop | sendKey={oneSendKey}", {
    reason: REASONS[10],
  }),
  ...answers("Inbox | ComposeDialog | conditional | (composing) ? …", { reason: REASONS[12] }),
];
