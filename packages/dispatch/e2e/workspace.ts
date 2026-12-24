import type { Actor, ActorOrigin } from "../web/src/api/types";
import { type FakeSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAgentMessage,
  createArtifactAsk,
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  getInbox,
  getIssue,
  patchIssue,
  replyToCommentDelivery,
  replyToMessageDelivery,
  resolveAsk,
  snoozeAsk,
} from "./api";
import {
  awaitDecisionBlock,
  awaitSeededInbox,
  type SeededInboxRow,
} from "./local-instance-support";
import { sessionIds } from "./session-ids";

const ARCHIVIST_SILENT_MS = 20 * 60_000;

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
  {
    capabilities: ["aside", "btw"],
    dir: "/workspaces/archivist",
    last_seen: Date.now() - ARCHIVIST_SILENT_MS,
    machine_id: "review-host",
    roles: ["archivist"],
    session_id: sessionIds.archivist,
    title: "Archivist",
  },
];
export const workspaceSessionIds = workspaceSessions.map((session) => session.session_id);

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

export const reviewSessions: FakeSession[] = [...workspaceSessions, ...claimHolderSessions];

export function reviewSessionsSeenAt(at: number): FakeSession[] {
  return reviewSessions.map((session) => ({
    ...session,
    last_seen: session.session_id === sessionIds.archivist ? at - ARCHIVIST_SILENT_MS : at,
  }));
}

const actor = (id: string, origin: Omit<ActorOrigin, "session_title"> = {}): Actor => {
  const session = reviewSessions.find((candidate) => candidate.session_id === id);
  if (session === undefined) throw new Error(`seedWorkspace: no workspace session ${id}`);
  return { id, kind: "session", origin: { ...origin, session_title: session.title } };
};

const as = (id: string) => ({ actor: actor(id), as: "agent" as const });

export { as as asWorkspaceSession };

const workflowSpec =
  "# Local testing workflow\n\nOne command, a seeded corpus, a signed-in browser.\n\n" +
  ':::ask{urgency="high" multiple="false"}\nWhich sign-in path?\n\n' +
  "- Cookie: the production identity, issued by the sign-in pool\n" +
  "- Header: a test/local harness identity\n:::\n";

export interface SeededWorkspace {
  readonly issues: Record<
    "workflow" | "child" | "broadcastOrder" | "snooze" | "folds" | "phone" | "retracted" | "rotate",
    string
  >;
  readonly asks: Record<
    "blocking" | "snoozed" | "answered" | "retracted" | "document" | "rotate",
    string
  >;
  readonly broadcast: { readonly id: string; readonly sessionIds: readonly string[] };
  readonly directMessage: string;
  readonly inboxLine: string;
}

export async function seedWorkspace({
  boundMs,
  signal,
}: {
  readonly boundMs: number;
  readonly signal?: AbortSignal;
}): Promise<SeededWorkspace> {
  const alice = { login: "alice" };

  await setLiveSessions(workspaceSessions);
  await Promise.all([
    createProject({ key: "CORE", name: "Core" }),
    createProject({ key: "OPS", name: "Ops" }),
  ]);

  const workflow = await createIssue({
    project: "CORE",
    spec: workflowSpec,
    title: "Local testing workflow for Dispatch",
  });
  const child = await createIssue({
    parent: workflow.key,
    project: "CORE",
    title: "Seed the local corpus",
  });
  const broadcastOrder = await createIssue({
    project: "CORE",
    title: "Broadcast recipients keep their send order",
  });
  const snooze = await createIssue({
    project: "CORE",
    title: "Snooze an Inbox row until tomorrow",
  });
  const folds = await createIssue({ project: "CORE", title: "Agents page freshness folds" });
  const phone = await createIssue({ project: "CORE", title: "Phone layout of the review sheet" });
  const retracted = await createIssue({
    project: "CORE",
    title: "A retracted ask stays in history",
  });
  const rotate = await createIssue({ project: "OPS", title: "Rotate the agent token" });
  const decisionBlockId = await awaitDecisionBlock(
    workflow.key,
    async () => (await getIssue(workflow.key)).open_asks ?? [],
    boundMs,
    signal
  );
  await Promise.all([
    patchIssue(workflow.key, { labels: ["dispatch"], priority: 1, status: "in_progress" }),
    patchIssue(broadcastOrder.key, { status: "needs_review" }),
    patchIssue(folds.key, { status: "backlog" }),
    patchIssue(phone.key, { status: "done" }),
    patchIssue(rotate.key, { status: "triage" }),
  ]);

  const blocking = await createAsk(
    folds.key,
    { question: "Fold a session unseen for ten minutes under Inactive?", urgency: "blocking" },
    { actor: actor(sessionIds.planner, { tmux: "legion:1.2" }), as: "agent" }
  );
  const snoozed = await createAsk(
    snooze.key,
    { question: "Snooze until tomorrow morning, or for a full day?", urgency: "high" },
    as(sessionIds.tester)
  );
  const answered = await createAsk(
    broadcastOrder.key,
    {
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Ship the recipient-order fix?",
    },
    as(sessionIds.reviewer)
  );
  const withdrawn = await createAsk(
    retracted.key,
    { question: "Keep the retracted ask out of the Inbox?" },
    as(sessionIds.planner)
  );
  const rotation = await createAsk(
    rotate.key,
    { question: "Rotate the token before or after the deploy?", urgency: "med" },
    as(sessionIds.reviewer)
  );
  const runbook = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart, reseed, reopen the signed-in URL.\n",
    name: "Runbook",
  });
  const [documentAsk] = await Promise.all([
    createArtifactAsk(
      runbook.artifact.id,
      { question: "Keep the runbook in the repository?" },
      as(sessionIds.tester)
    ),
    snoozeAsk(snoozed.id, new Date(Date.now() + 24 * 3_600_000).toISOString(), alice),
    answerAsk(answered.id, { expected_edited_at: null, selected: ["Ship"] }, alice),
    resolveAsk(
      withdrawn.id,
      { kind: "retracted", reason: "Answered live." },
      as(sessionIds.planner)
    ),
  ]);

  const review = await createComment(
    broadcastOrder.key,
    { body: "Reviewing the diff." },
    as(sessionIds.reviewer)
  );
  await createComment(broadcastOrder.key, {
    body: "Thanks - the order the sender ticked is the whole point.",
    reply_to: review.id,
  });
  const mention = await createComment(broadcastOrder.key, {
    body: "@Tester please re-run the broadcast spec",
    delivery: "btw",
    mentions: [{ target: `session:${sessionIds.tester}` }],
  });
  await replyToCommentDelivery(
    mention.id,
    { attempt: 1, body: "Re-ran: 2 passed." },
    actor(sessionIds.tester)
  );

  const directMessage = await createAgentMessage(
    sessionIds.planner,
    { body: "How far is the plan?", delivery: "aside" },
    alice
  );
  await replyToMessageDelivery(
    directMessage.id,
    { attempt: 1, body: "Half-way; the seed is next." },
    actor(sessionIds.planner)
  );

  const broadcast = await createBroadcast(
    {
      body: "Stand down and report status.",
      delivery: "steer",
      session_ids: [sessionIds.tester, sessionIds.observer, sessionIds.planner],
    },
    alice
  );
  if ((broadcast.excluded ?? []).length > 0) {
    throw new Error(`seedWorkspace: the broadcast excluded ${JSON.stringify(broadcast.excluded)}`);
  }
  const plannerCopy = (broadcast.recipients ?? []).find(
    (recipient) => recipient.session_id === sessionIds.planner
  );
  if (plannerCopy === undefined) throw new Error("seedWorkspace: the planner received no copy");
  await replyToMessageDelivery(
    plannerCopy.message.id,
    { attempt: 1, body: "Standing down; build is green." },
    actor(sessionIds.planner)
  );

  const inbox: readonly SeededInboxRow[] = [
    { askId: blocking.id, kind: "ask", made: `the blocking ask on ${folds.key}` },
    { askId: snoozed.id, kind: "ask", made: `the snoozed ask on ${snooze.key}` },
    { askId: rotation.id, kind: "ask", made: `the rotate ask on ${rotate.key}` },
    { askId: documentAsk.id, kind: "ask", made: "the runbook document's ask" },
    {
      blockId: decisionBlockId,
      issueKey: workflow.key,
      kind: "block",
      made: `the spec decision block on ${workflow.key}`,
    },
  ];
  const matched = await awaitSeededInbox(inbox, () => getInbox({ login: "alice" }), {
    boundMs,
    signal,
  });

  return {
    asks: {
      answered: answered.id,
      blocking: blocking.id,
      document: documentAsk.id,
      retracted: withdrawn.id,
      rotate: rotation.id,
      snoozed: snoozed.id,
    },
    broadcast: {
      id: broadcast.id,
      sessionIds: (broadcast.recipients ?? []).map((recipient) => recipient.session_id),
    },
    directMessage: directMessage.id,
    inboxLine: matched.line,
    issues: {
      broadcastOrder: broadcastOrder.key,
      child: child.key,
      folds: folds.key,
      phone: phone.key,
      retracted: retracted.key,
      rotate: rotate.key,
      snooze: snooze.key,
      workflow: workflow.key,
    },
  };
}
