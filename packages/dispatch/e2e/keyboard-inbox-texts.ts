/** The words of the Inbox the keyboard rows walk: the session that asks, the three asks of the
 *  plain Inbox and the reading pane's two questions. `keyboard-inbox.ts`'s seeds write them on the
 *  real stack, and the stubbed rows' states (`stub/answers/states/keyboard-inbox.ts`) write them
 *  for the value test; this module holds no Playwright, so both may import it. */

export const session = {
  actor: { kind: "session" as const, id: "e2e-keyboard-inbox" },
  as: "agent" as const,
};

/** The project every Inbox row below is on, but the reading pane's. */
export const INBOX_PROJECT = { key: "CORE", name: "Core" } as const;

/** The three issues of the plain Inbox, in the order they are made, each with its one ask. */
export const INBOX_TITLES = ["First", "Second", "Third"] as const;

/** The question asked on the issue titled `title`. */
export function inboxQuestion(title: string): string {
  return `${title} decision`;
}

/** The reading pane's project. */
export const PANE_PROJECT = { key: "PANE", name: "Pane keyboard" } as const;

/** A document taller than the pane: 80 paragraphs run several screens past the bottom of the
 *  column, so every scrolling key has somewhere to go. */
const handoverLines = Array.from(
  { length: 80 },
  (_, index) =>
    `Handover note ${index + 1}: the ledger and the mirror each keep a clock of their own.`
);

/** The issue whose spec the pane draws as a document, at the top priority. */
export const HANDOVER = {
  title: "Ledger handover",
  priority: 0,
  spec: ["# Ledger handover", "", ...handoverLines.flatMap((line) => [line, ""])].join("\n"),
  /** The summary of the session's request to approve it. */
  summary: "The handover draft.",
} as const;

export const RETRY_QUESTION = "Should the mirror keep retrying after a refused lease?";

/** The issue of the question in no document, which the pane draws as a card. */
export const RETRY = {
  title: "Retry budget",
  priority: 1,
  options: [{ label: "Yes" }, { label: "No" }],
} as const;

export interface PaneSeed {
  /** The approval request the pane draws as a document, which is the taller one. */
  approvalAskId: string;
  /** The question in no document, which the pane draws as a card. */
  cardAskId: string;
}
