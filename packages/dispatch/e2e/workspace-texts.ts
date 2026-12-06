/** The workspace's sessions and the words `seedWorkspace` writes (`e2e/workspace.ts`), in a
 *  module that loads no Playwright: the seed writes them, and the stubbed layout families'
 *  entries (`e2e/stub/answers/inventory/layout-stress.ts`) answer what the server stores of them,
 *  so the value test, which loads those entries without Playwright (plan D1), reads the same
 *  words the seed wrote. */
import type { FakeSession } from "./agents";
import { sessionIds } from "./session-ids";

// Four sessions carry no `last_seen`, which the fake Envoy answers as "live now" on every read,
// so they never fall under `Quiet` however long an instance runs. The Archivist is the one that
// must: twenty minutes stale already, it only grows staler after this module is evaluated.
export const workspaceSessions: FakeSession[] = [
  {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/planner",
    machine_id: "build-host",
    roles: ["planner"],
    session_id: sessionIds.planner,
    title: "Planner",
  },
  {
    capabilities: ["aside", "btw", "steer"],
    dir: "/workspaces/tester",
    machine_id: "build-host",
    roles: ["tester"],
    session_id: sessionIds.tester,
    title: "Tester",
  },
  {
    capabilities: ["aside"],
    dir: "/workspaces/reviewer",
    machine_id: "review-host",
    roles: ["reviewer"],
    session_id: sessionIds.reviewer,
    title: "Reviewer",
  },
  {
    capabilities: ["btw", "steer"],
    dir: "/workspaces/observer",
    machine_id: "build-host",
    roles: [],
    session_id: sessionIds.observer,
    title: "Observer",
  },
  // Twenty minutes stale: the Agents page lists it under `Quiet` (`agent-groups.ts`'s
  // `QUIET_AFTER_MS`, ten minutes).
  {
    capabilities: ["aside", "btw"],
    dir: "/workspaces/archivist",
    last_seen: Date.now() - 20 * 60_000,
    machine_id: "review-host",
    roles: ["archivist"],
    session_id: sessionIds.archivist,
    title: "Archivist",
  },
];
export const workspaceSessionIds = workspaceSessions.map((session) => session.session_id);

/** Two sessions beside the workspace's, named as many of production's claim holders are: one by
 *  a title of 56 characters led by an emoji, as a person titles a session, and one by nothing but
 *  its id, a session-id-shaped string, which is what a session whose title is its id reads as.
 *  Each holds work in the review corpus (`e2e/review-seed.ts`), which alone registers them
 *  (`reviewSessions`): the Agents page of every other spec lists the five sessions above, and
 *  the review corpus's lists these two under Active beside them. Neither carries a `last_seen`,
 *  so both stay live however long a run takes. The titles are invented and name no one. */
const claimHolderSessions: FakeSession[] = [
  {
    capabilities: ["aside"],
    dir: "/workspaces/cache",
    machine_id: "build-host",
    roles: [],
    session_id: sessionIds.cacheWarm,
    title: "🛠️ FIX: Keep the build cache warm when a runner restarts",
  },
  {
    capabilities: ["aside"],
    dir: "/workspaces/untitled",
    machine_id: "review-host",
    roles: [],
    session_id: sessionIds.untitled,
    title: sessionIds.untitled,
  },
];

/** The registry the review corpus writes, which the visual review puts back after Playwright's
 *  own setup cleared it (`e2e/visual.e2e.ts`): the workspace's sessions and the claim holders
 *  beside them. */
export const reviewSessions: FakeSession[] = [...workspaceSessions, ...claimHolderSessions];

export const workflowSpec =
  "# Local testing workflow\n\nOne command, a seeded corpus, a signed-in browser.\n\n" +
  ':::ask{urgency="high" multiple="false"}\nWhich sign-in path?\n\n' +
  "- Cookie: the production identity, issued by the sign-in pool\n" +
  "- Header: a test/local harness identity\n:::\n";

/** The workspace's two projects. */
export const WORKSPACE_PROJECTS = [
  { key: "CORE", name: "Core" },
  { key: "OPS", name: "Ops" },
];

/** The issues `seedWorkspace` makes, in the order it makes them, each by its title. */
export const WORKSPACE_TITLES = {
  workflow: "Local testing workflow for Dispatch",
  child: "Seed the local corpus",
  broadcastOrder: "Broadcast recipients keep their send order",
  snooze: "Snooze an Inbox row until tomorrow",
  folds: "Agents page freshness folds",
  phone: "Phone layout of the review sheet",
  retracted: "A retracted ask stays in history",
  rotate: "Rotate the agent token",
};

/** The asks `seedWorkspace` writes, each as its create takes it. */
export const WORKSPACE_ASKS = {
  blocking: {
    question: "Fold a session unseen for ten minutes under Inactive?",
    urgency: "blocking" as const,
  },
  snoozed: {
    question: "Snooze until tomorrow morning, or for a full day?",
    urgency: "high" as const,
  },
  answered: {
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Ship the recipient-order fix?",
  },
  withdrawn: { question: "Keep the retracted ask out of the Inbox?" },
  rotation: { question: "Rotate the token before or after the deploy?", urgency: "med" as const },
  document: { question: "Keep the runbook in the repository?" },
};

/** The tmux place the Planner stamps on the blocking ask. */
export const BLOCKING_ASK_TMUX = "legion:1.2";

/** The project document `seedWorkspace` writes, which its document ask is on. */
export const RUNBOOK = {
  content: "# Runbook\n\nRestart, reseed, reopen the signed-in URL.\n",
  name: "Runbook",
};

/** How the Planner retracts its withdrawn ask. */
export const RETRACTION = { kind: "retracted" as const, reason: "Answered live." };

/** The broadcast-order issue's Conversation: the Reviewer's comment, the reader's reply under it,
 *  the reader's mention of the Tester, and the Tester's reply to it. */
export const WORKSPACE_COMMENTS = {
  review: "Reviewing the diff.",
  thanks: "Thanks - the order the sender ticked is the whole point.",
  mention: "@Tester please re-run the broadcast spec",
  mentionReply: "Re-ran: 2 passed.",
};

/** The reader's direct message to the Planner, and its reply. */
export const DIRECT_MESSAGE = { body: "How far is the plan?", delivery: "aside" as const };
export const DIRECT_MESSAGE_REPLY = "Half-way; the seed is next.";

/** The reader's broadcast, and the Planner's reply to its copy. Not alphabetical on purpose: the
 *  broadcast page must list its recipients in the order sent. */
export const BROADCAST = {
  body: "Stand down and report status.",
  delivery: "steer" as const,
  session_ids: [sessionIds.tester, sessionIds.observer, sessionIds.planner],
};
export const BROADCAST_REPLY = "Standing down; build is green.";
