import type { InboxRow, SessionAskCount } from "../../api/types";

/**
 * A session's counts of the open asks it wrote, in a module of its own rather than on the Agents
 * page: the machine pages draw the same counts per pane and per row, and importing them from
 * `AgentsPage.tsx` would pull that whole page - its composer, its broadcast queue, its keymap -
 * into every machine page's chunk.
 */

/** Open asks from each session whose turn is the viewer's, keyed by session ID. */
export type NeedsYouBySession = ReadonlyMap<string, number>;

/** Open asks a session authored, tallied by that session's id, over the Inbox's rows, each over
 *  the rows it counts (`keep`, every row by default). No page draws it: it is the browser-side
 *  statement of the rule the server's by-session read applies for both card numbers
 *  (`sessionAskCounts` in the server's `api/inbox_counts.go`), and `inbox-counts.test.ts` holds
 *  both to the table of cases that read is held to. */
export function tallyBySession(
  asks: readonly InboxRow[],
  keep: (ask: InboxRow) => boolean = () => true
): Map<string, number> {
  const counts = new Map<string, number>();
  for (const ask of asks) {
    if (ask.author.kind !== "session" || !keep(ask)) continue;
    counts.set(ask.author.id, (counts.get(ask.author.id) ?? 0) + 1);
  }
  return counts;
}

/** What the Agents page draws for each session, keyed by its id. */
export interface SessionTallies {
  /** Every issue key an open ask by the session names, the Agents page's search field. */
  readonly issueKeys: ReadonlyMap<string, readonly string[]>;
  /** Its open asks whose turn is the session's, on anybody's issue, snoozes ignored. */
  readonly waitingOnAgent: ReadonlyMap<string, number>;
  /** Its open asks waiting on the reader (`waitingOnYou`'s rule). */
  readonly waitingOnYou: NeedsYouBySession;
}

/** The by-session count read's answer (`sessionAskCountsQuery`) as the Agents page looks it up. A
 *  session the answer does not list wrote no ask the Inbox lists: it has no count and no key. */
export function sessionTallies(sessions: readonly SessionAskCount[]): SessionTallies {
  return {
    issueKeys: new Map(sessions.map((entry) => [entry.session_id, entry.issue_keys ?? []])),
    waitingOnAgent: new Map(sessions.map((entry) => [entry.session_id, entry.waiting_on_agent])),
    waitingOnYou: new Map(sessions.map((entry) => [entry.session_id, entry.waiting_on_you])),
  };
}
