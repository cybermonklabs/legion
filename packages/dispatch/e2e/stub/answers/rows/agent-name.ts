/** Row entry lists for `e2e/agent-name.stub.e2e.ts`.
 *
 *  The four rows of the three sessions are of the agent-name state, in which the reader already
 *  holds the running issue's spec mark, so the List and Board row's two visits to that spec send
 *  no write and read nothing back. The two rows that open a Conversation, the phone one and the
 *  long name's, claim nothing of the issue read mark its dwell may send, so they leave it
 *  unanswered: the fixture aborts it and fails nothing (`unanswered`). The shell's reads are the
 *  smoke family's, except the asks count, which is two in the agent-name state; the long name's row
 *  takes the empty lists of `AGT-1` and the project's architecture sources from the agent-name
 *  state, which name no id of it. */
import type { RowSpec } from "../types";

const FILE = "agent-name.stub.e2e.ts";

/** The shell's reads every page makes, at every width. */
const SHELL = [
  "smoke-whoami",
  "smoke-credential-requests",
  "smoke-me-agents-state",
  "smoke-me-replies-count",
];

/** The shell's reads beside the desktop sidebar's. */
const DESKTOP_SHELL = [...SHELL, "smoke-pinned-issues", "smoke-priorities-summary"];

/** What every page of the agent-name state reads beside the smoke family's shell: the asks
 *  waiting on the reader, and the states of the sessions it names, in each of the three sets a
 *  page may send as it names them. */
const STATE_SHELL = [
  "agent-name-asks-waiting-count",
  "agent-name-agent-states",
  "agent-name-agent-states-2",
  "agent-name-agent-states-3",
];

/** What every page of the project reads beside the shell: its sessions, the project, its Inbox
 *  and the reader's issue state. */
const PAGE = [
  ...STATE_SHELL,
  "agent-name-agents",
  "agent-name-projects",
  "agent-name-architecture-sources",
  "agent-name-inbox",
  "smoke-me-state",
];

/** The project's Board and List, with its Blocked on you count. */
const PROJECT = [
  "agent-name-project-inbox",
  "agent-name-project-asks-waiting-count",
  ...PAGE,
  "agent-name-project-issues",
  "agent-name-project-open-issues",
  "agent-name-issues",
];

export const agentNameRows: readonly RowSpec[] = [
  {
    file: FILE,
    title:
      "on a phone the ask card's asker still opens its copy handles, and the live link beside it opens the conversation @phone @phone-only @pr",
    state: "agent-name",
    entries: [
      ...SHELL,
      ...STATE_SHELL,
      "smoke-me-replies-inbox",
      "agent-name-agents",
      "agent-name-inbox",
      "agent-name-issue-subscribers",
    ],
  },
  {
    file: FILE,
    title:
      "a claimed issue's Conversation fits a phone screen with its agent turns @phone @phone-only @pr",
    state: "agent-name",
    entries: [
      ...SHELL,
      ...PAGE,
      "agent-name-run-issue",
      "agent-name-run-issue-asks",
      "agent-name-run-issue-ask-threads",
      "agent-name-run-ask",
      "agent-name-stop-ask",
      "agent-name-ask-reads",
      "agent-name-run-issue-comments-page",
      "agent-name-run-issue-comments",
      "agent-name-run-issue-events-first",
      "agent-name-run-issue-events-head",
      "agent-name-run-issue-messages",
      "agent-name-issue-handoffs",
      "agent-name-issue-subscribers",
    ],
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
  {
    file: FILE,
    title:
      "a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent @pr",
    state: "agent-name",
    entries: [
      ...DESKTOP_SHELL,
      ...PROJECT,
      "agent-name-run-issue",
      "agent-name-run-issue-asks",
      "agent-name-run-ask",
      "agent-name-stop-ask",
      "agent-name-ask-reads",
      "agent-name-run-issue-comments",
      "agent-name-run-issue-coverage",
      "agent-name-run-issue-decisions",
      "agent-name-issue-subscribers",
      "agent-name-run-spec",
      "agent-name-run-spec-blocks",
      "agent-name-run-spec-text",
      "agent-name-run-document-read",
      "agent-name-run-spec-references",
    ],
  },
  {
    file: FILE,
    title:
      "a tap on a board card's agent link opens the agent rather than dragging the card @phone @phone-only @pr",
    state: "agent-name",
    entries: [...SHELL, ...PROJECT],
  },
  {
    file: FILE,
    title: "a long agent name with no space never widens the Conversation tab @pr",
    state: "agent-name-long",
    entries: [
      ...DESKTOP_SHELL,
      "smoke-inbox",
      "smoke-me-state",
      "agent-name-architecture-sources",
      "agent-name-issue-handoffs",
      "agent-name-issue-subscribers",
      "smoke-asks-waiting-count",
      "agent-name-long-agents",
      "agent-name-long-agent-states",
      "agent-name-long-projects",
      "agent-name-long-issue",
      "agent-name-long-issue-asks",
      "agent-name-long-issue-ask-threads",
      "agent-name-long-issue-comments-page",
      "agent-name-long-issue-comments",
      "agent-name-long-issue-events-first",
      "agent-name-long-issue-events-head",
      "agent-name-long-issue-messages",
      "agent-name-long-replies",
    ],
    unanswered: ["PUT /api/v1/me/issues/{key}/state"],
  },
];
