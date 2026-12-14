/** Row entry lists for `e2e/inbox-search.stub.e2e.ts`, one for each row.
 *
 *  Every row but the stepped one reads the eight questions of `inbox-search`, with the credential
 *  request above them and the section's capabilities beside it. At the reading column's width the
 *  column opens the row the selection is on, and its card reads that question's issue's
 *  subscribers, or the project document's; as the typed text hides the selected row the
 *  selection moves to the next one, so each row is served the subscribers of every question its
 *  steps leave selected. The rows that open the assignee filter read the people who have signed
 *  in. Below the column's width the short rows draw no card and the shell no sidebar; the drawer
 *  over the Agents page draws a card for each of Alice's questions and reads each author's counts
 *  of them. Every row is served the asks part of the Inbox number and the states of every set of
 *  agents its page may name. No row sends a write. */
import type { RowEntryItem, RowSpec } from "../types";

const FILE = "inbox-search.stub.e2e.ts";

/** The shell's reads that name no id, as the smoke family answers them for a reader with no
 *  thread and no live session. */
const SHELL = [
  "smoke-whoami",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
  "smoke-me-replies-inbox",
  "smoke-agents",
] as const;

/** The sidebar's reads at the column's width. */
const SIDEBAR = ["smoke-pinned-issues", "smoke-priorities-summary"] as const;

/** The states of the agents a page names, one entry for each set of them the recordings show:
 *  which sets a row sends depends on when its page names each session, so every row is served all
 *  six, and an entry no request reaches costs nothing. */
const AGENT_STATES = [
  "inbox-search-agent-states",
  "inbox-search-agent-states-2",
  "inbox-search-agent-states-3",
  "inbox-search-agent-states-4",
  "inbox-search-agent-states-5",
  "inbox-search-agent-states-6",
] as const;

/** The eight questions, what stands above them, the asks part of the Inbox number, the states of
 *  the agents the page names, and each author's counts of its questions, which any row that opens
 *  the drawer over the Agents page reads. */
const SEARCHED = [
  "inbox-search-inbox",
  "inbox-search-credential-requests",
  "inbox-threads-replies-credential-capabilities",
  "inbox-search-asks-waiting-count",
  ...AGENT_STATES,
  "inbox-search-session-ask-counts",
] as const;

/** A row of the eight questions at the column's width, which also reads `extra`. */
function wide(title: string, extra: readonly RowEntryItem[]): RowSpec {
  return {
    file: FILE,
    title,
    state: "inbox-search",
    entries: [...SHELL, ...SIDEBAR, ...SEARCHED, "inbox-search-projects", ...extra],
  };
}

const L1 = "inbox-search-ledger-1-subscribers";
const L2 = "inbox-search-ledger-2-subscribers";
const M1 = "inbox-search-mirror-1-subscribers";
const M2 = "inbox-search-mirror-2-subscribers";

export const inboxSearchRows: readonly RowSpec[] = [
  wide("the header holds one Search asks box, which `f` puts the focus in @pr", [
    L1,
    "inbox-search-users",
  ]),
  wide(
    "two words keep the rows holding both, matched on the key, the title, the question and the author @pr",
    [L1, L2, M1, M2]
  ),
  wide("the row last clicked and the row under the pointer drop with the rest @pr", [L1, M1]),
  wide(
    "the text narrows inside the assignee filter, ?agent= and ?section=needs-you, and leaves the sections above the bands alone @pr",
    [L1, L2, M1, M2, "inbox-search-users"]
  ),
  wide("the band counts and the row ordinals count the narrowed list @pr", [L1, L2]),
  wide("a marked row the box hides leaves the bulk count and comes back marked @pr", [L1, M1]),
  wide("text matching no row says so ahead of every other empty line @pr", [L1]),
  wide("the box keeps the focus through a word that matches no row @pr", [L1]),
  wide("a question on a project document is found by a word of the document's name @pr", [
    L1,
    M1,
    "inbox-search-document-subscribers",
  ]),
  wide("the typed text rides in the address, cut to the cap, and survives a reload and `j` @pr", [
    L1,
    L2,
  ]),
  wide("Clear agent filter keeps the typed text and the list it narrows @pr", [L2]),
  wide("Escape leaves the box for the selected row, and clearing it restores every row @pr", [
    L1,
    L2,
  ]),
  wide("Escape leaves a column held open over a hidden row for the row `l` was pressed on @pr", [
    L1,
  ]),
  {
    file: FILE,
    title: "a step that moves nothing inside a held column leaves Escape its way back @pr",
    state: "inbox-search-stepped",
    entries: [
      ...SHELL,
      ...SIDEBAR,
      "smoke-credential-requests",
      "inbox-search-stepped-inbox",
      "inbox-search-stepped-projects",
      "inbox-search-stepped-top-subscribers",
      "inbox-search-stepped-asks-waiting-count",
      ...AGENT_STATES,
    ],
  },
  {
    file: FILE,
    title: "the box narrows the short rows at 1024 px and at 390 px @pr",
    state: "inbox-search",
    entries: [...SHELL, ...SEARCHED],
  },
  wide("the drawer's box narrows its own list, writes no address, and leaves `l` idle @pr", [
    L1,
    L2,
  ]),
];
