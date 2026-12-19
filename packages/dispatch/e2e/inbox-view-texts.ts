/** What `inbox-view.ts#seedEveryField` writes, as data: the eleven rows the Inbox's **View** menu
 *  and **Filter** bar are read over, with every title, text and field they are made with, and the
 *  ids a run of the seed returns. No Playwright, so the stubbed rows' state
 *  (`stub/answers/states/inbox-view.ts`) makes the same rows from the same words, and the seed and
 *  the state never hold two copies of them.
 *
 *  Everything here is made up: this repository is public, so nothing names a real person, host
 *  or project.
 */
import type { IssuePriority } from "../web/src/api/types";

export const EVERY_FIELD_CORE = { key: "CORE", name: "Core" } as const;

/** MIRROR names carol, which is how she is a person who has signed in and so a person an issue
 *  may be handed to; the issue the seed makes in MIRROR is alice's own. */
export const EVERY_FIELD_MIRROR = { key: "MIRROR", name: "Mirror" } as const;
export const EVERY_FIELD_MIRROR_OWNER = "carol";

/** One of the five questions, on an issue of its own in CORE: the issue's priority (none where
 *  null), the urgency the session asks at (none named where undefined, which the server reads as
 *  `med`), and who holds the issue. */
export interface EveryFieldQuestion {
  readonly title: string;
  readonly priority: IssuePriority | null;
  readonly urgency: "blocking" | "high" | "low" | "med" | undefined;
  readonly assignee: string;
}

export const EVERY_FIELD_QUESTIONS: readonly EveryFieldQuestion[] = [
  { assignee: "alice", priority: 0, title: "Ledger rollout", urgency: "blocking" },
  { assignee: "alice", priority: 1, title: "Mirror retries", urgency: "high" },
  // Bob's question, which a clarification hands back to the session: the one row under Waiting
  // on agents, so that banding has more than one band to show.
  { assignee: "bob", priority: 2, title: "Lease handover", urgency: "low" },
  { assignee: "alice", priority: 3, title: "Clock drift", urgency: "med" },
  // Carol's question: the third holder, and the row that was nobody's before every project
  // named a default assignee.
  { assignee: "carol", priority: null, title: "Replay budget", urgency: undefined },
];

/** What each question asks, by its issue's title. */
export function everyFieldQuestionText(title: string): string {
  return `${title}: what is the rule?`;
}

/** Which question the reader's clarification hands back to the session, and what it says. */
export const EVERY_FIELD_HANDED = 2;
export const EVERY_FIELD_HANDED_REPLY = "Checking the lease now.";

export const EVERY_FIELD_DECISION_BLOCK = "rollout-order";

/** The issue whose spec holds the decision block, at P1. */
export const EVERY_FIELD_DECISION = {
  priority: 1,
  spec: [
    "# Rollout order",
    "",
    "The ledger and the mirror each keep a clock of their own.",
    "",
    `:::ask{#${EVERY_FIELD_DECISION_BLOCK} urgency="med" multiple="false" state="open"}`,
    "Which service moves first?",
    "",
    "- Ledger first",
    "- Mirror first",
    ":::",
    "",
  ].join("\n"),
  title: "Rollout order",
} as const;

/** The issue whose spec the session asks the reader to approve, at P2. */
export const EVERY_FIELD_APPROVAL = {
  priority: 2,
  spec: "# Window size\n\nThe mirror replays the last hour.\n",
  summary: "The window draft.",
  title: "Window size",
} as const;

/** The comment thread the reader started on a P3 issue, with the session's reply. */
export const EVERY_FIELD_COMMENT = {
  priority: 3,
  reply: "Done: the clock test is green.",
  root: "Please fix the flaky clock test.",
  title: "Audit clock",
} as const;

/** The issue message thread the reader started in MIRROR, with the session's reply. */
export const EVERY_FIELD_MESSAGE = {
  reply: "On the mirror, replaying.",
  root: "Where is the nightly build?",
  title: "Mirror runbook",
} as const;

/** The one-off message the reader sent the session, with its reply. */
export const EVERY_FIELD_AGENT = {
  body: "What is the rollout status?",
  replies: ["Green."],
} as const;

/** The comment thread the reader has already read: a row of the list like any other. */
export const EVERY_FIELD_READ = {
  reply: "It moved to 03:00 last week.",
  root: "Is the nightly mirror job still at 02:00?",
  title: "Retired note",
} as const;

/** An ask's row and the issue it is on. */
export interface AskOnIssue {
  readonly ask: string;
  readonly issue: string;
}

/** A thread's root, which its row is addressed by, and the issue it is on. */
export interface ThreadOnIssue {
  readonly thread: string;
  readonly issue: string;
}

/** The ids one run of the seed made, each row's by what it is. */
export interface EveryFieldIds {
  /** The five questions, in `EVERY_FIELD_QUESTIONS`'s order. */
  readonly questions: readonly AskOnIssue[];
  readonly decision: AskOnIssue;
  readonly approval: AskOnIssue;
  readonly comment: ThreadOnIssue;
  readonly message: ThreadOnIssue;
  /** The one-off message to the session, which its Agent row is addressed by. */
  readonly agent: string;
  readonly read: ThreadOnIssue;
}
