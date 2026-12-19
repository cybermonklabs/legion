import type { Actor, ActorOrigin } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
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
  getBroadcast,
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
  awaitFact,
  awaitSeededInbox,
  type SeededInboxRow,
} from "./local-instance-support";
import { sessionIds } from "./session-ids";
import {
  BLOCKING_ASK_TMUX,
  BROADCAST,
  BROADCAST_REPLY,
  DIRECT_MESSAGE,
  DIRECT_MESSAGE_REPLY,
  RETRACTION,
  RUNBOOK,
  reviewSessions,
  WORKSPACE_ASKS,
  WORKSPACE_COMMENTS,
  WORKSPACE_PROJECTS,
  WORKSPACE_TITLES,
  workflowSpec,
  workspaceSessions,
} from "./workspace-texts";

// One realistic workspace, built through the public API, that fills every surface only a human
// acts on: the Inbox (open, snoozed and document asks), the Agents page (open rows and both
// folds), a direct message, a broadcast and an issue's Conversation. `e2e/workspace.e2e.ts`
// proves each surface renders non-empty.

/** `id`'s session of `reviewSessions` as a write names it, its title stamped in `origin`
 *  beside whatever else `origin` says (`seedWorkspace`). */
const actor = (id: string, origin: Omit<ActorOrigin, "session_title"> = {}): Actor => {
  const session = reviewSessions.find((candidate) => candidate.session_id === id);
  if (session === undefined) throw new Error(`seedWorkspace: no workspace session ${id}`);
  return { id, kind: "session", origin: { ...origin, session_title: session.title } };
};

/** A write's options as `id`'s session (`actor`), through the agent bearer. */
const as = (id: string) => ({ actor: actor(id), as: "agent" as const });

export { as as asWorkspaceSession };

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
  /** The pass line of the seed's wait for its Inbox rows:
   *  `inbox rows: 5 of 5 declared rows matched in 1 read`. */
  readonly inboxLine: string;
}

/** Seeds the workspace into an empty database and the fake Envoy. Every write goes through the
 *  public API, as alice for a human and through the agent bearer for a session. A session's
 *  write carries its title in `origin`, as an agent's Dispatch tools stamp it (`toolActor` in
 *  `packages/envoy-client/src/dispatch-execute.ts`), so the surfaces that read the stamped title
 *  rather than the live registry (the Inbox's author chip) name it too.
 *
 *  It waits twice for what the document service settles after a write answered: for the spec's
 *  decision block (`awaitDecisionBlock`), and at the end for the Inbox rows it declares
 *  (`awaitSeededInbox`), which every caller reads next. Each wait gets the whole of `boundMs`, the
 *  bound its caller's own checks use, so a browser row's seed gives up before the row's own
 *  clock ends it and hides the wait's message. The abort of `signal` stops the Inbox wait. */
export async function seedWorkspace({
  boundMs,
  signal,
}: {
  readonly boundMs: number;
  readonly signal?: AbortSignal;
}): Promise<SeededWorkspace> {
  const alice = { login: "alice" };

  await setLiveSessions(workspaceSessions);
  await Promise.all(WORKSPACE_PROJECTS.map((project) => createProject(project)));

  // A human's issue is assigned to its creator, so every issue here is alice's.
  //
  // The issues are created ONE AT A TIME rather than in one round, and those six round trips
  // are deliberate: the server numbers an issue's key as it inserts it, so a round of seven
  // races and the child is CORE-2 on one run and CORE-3 on the next. Nothing read that order
  // until the visual review began comparing rendered pages against committed baselines
  // (e2e/visual.e2e.ts), and a key printed on a page is a key in a baseline - the first two
  // container runs of that layer differed on the Children tab, the project's issue list and
  // the Inbox, in the key's own digits and nowhere else.
  const workflow = await createIssue({
    project: "CORE",
    spec: workflowSpec,
    title: WORKSPACE_TITLES.workflow,
  });
  const child = await createIssue({
    parent: workflow.key,
    project: "CORE",
    title: WORKSPACE_TITLES.child,
  });
  const broadcastOrder = await createIssue({
    project: "CORE",
    title: WORKSPACE_TITLES.broadcastOrder,
  });
  const snooze = await createIssue({ project: "CORE", title: WORKSPACE_TITLES.snooze });
  const folds = await createIssue({ project: "CORE", title: WORKSPACE_TITLES.folds });
  const phone = await createIssue({ project: "CORE", title: WORKSPACE_TITLES.phone });
  const retracted = await createIssue({ project: "CORE", title: WORKSPACE_TITLES.retracted });
  const rotate = await createIssue({ project: "OPS", title: WORKSPACE_TITLES.rotate });
  // Before the patch below, not after the whole seed: the ask the workflow issue's spec
  // declares is written by the document service on its own, some time after `createIssue`
  // answered, and the patch writes an event of its own against the same issue. Each lands with
  // the sequence number of the moment it happened, and the Activity tab is that sequence
  // newest first, so without this the "asked" and "updated the issue" rows swapped places
  // between two runs of the drift probe. Waiting here puts the ask before the patch in every
  // run.
  const decisionBlockId = await awaitDecisionBlock(
    workflow.key,
    async () => (await getIssue(workflow.key)).open_asks ?? [],
    boundMs
  );
  await Promise.all([
    patchIssue(workflow.key, { labels: ["dispatch"], priority: 1, status: "in_progress" }),
    patchIssue(broadcastOrder.key, { status: "needs_review" }),
    patchIssue(folds.key, { status: "backlog" }),
    patchIssue(phone.key, { status: "done" }),
    patchIssue(rotate.key, { status: "triage" }),
  ]);

  // Five asks and the runbook, one at a time for the reason the issues above are: an Inbox row
  // is ordered by its ask's own creation, so a round of six ties and two rows of equal urgency
  // swap places between runs. The visual review's baseline of the Inbox is what reads that
  // order, and the first two container runs differed by exactly those two rows.
  const blocking = await createAsk(folds.key, WORKSPACE_ASKS.blocking, {
    actor: actor(sessionIds.planner, { tmux: BLOCKING_ASK_TMUX }),
    as: "agent",
  });
  const snoozed = await createAsk(snooze.key, WORKSPACE_ASKS.snoozed, as(sessionIds.tester));
  const answered = await createAsk(
    broadcastOrder.key,
    WORKSPACE_ASKS.answered,
    as(sessionIds.reviewer)
  );
  const withdrawn = await createAsk(
    retracted.key,
    WORKSPACE_ASKS.withdrawn,
    as(sessionIds.planner)
  );
  const rotation = await createAsk(rotate.key, WORKSPACE_ASKS.rotation, as(sessionIds.reviewer));
  const runbook = await createProjectDocument("CORE", RUNBOOK);
  const [documentAsk] = await Promise.all([
    createArtifactAsk(runbook.artifact.id, WORKSPACE_ASKS.document, as(sessionIds.tester)),
    snoozeAsk(snoozed.id, new Date(Date.now() + 24 * 3_600_000).toISOString(), alice),
    answerAsk(
      answered.id,
      { expected_edited_at: null, selected: [WORKSPACE_ASKS.answered.options[0]?.label ?? ""] },
      alice
    ),
    resolveAsk(withdrawn.id, RETRACTION, as(sessionIds.planner)),
  ]);

  const review = await createComment(
    broadcastOrder.key,
    { body: WORKSPACE_COMMENTS.review },
    as(sessionIds.reviewer)
  );
  await createComment(broadcastOrder.key, {
    body: WORKSPACE_COMMENTS.thanks,
    reply_to: review.id,
  });
  const mention = await createComment(broadcastOrder.key, {
    body: WORKSPACE_COMMENTS.mention,
    delivery: "btw",
    mentions: [{ target: `session:${sessionIds.tester}` }],
  });
  await replyToCommentDelivery(
    mention.id,
    { attempt: 1, body: WORKSPACE_COMMENTS.mentionReply },
    actor(sessionIds.tester)
  );

  const directMessage = await createAgentMessage(sessionIds.planner, DIRECT_MESSAGE, alice);
  await replyToMessageDelivery(
    directMessage.id,
    { attempt: 1, body: DIRECT_MESSAGE_REPLY },
    actor(sessionIds.planner)
  );

  const broadcast = await createBroadcast(BROADCAST, alice);
  if ((broadcast.excluded ?? []).length > 0) {
    throw new Error(`seedWorkspace: the broadcast excluded ${JSON.stringify(broadcast.excluded)}`);
  }
  const plannerCopy = (broadcast.recipients ?? []).find(
    (recipient) => recipient.session_id === sessionIds.planner
  );
  if (plannerCopy === undefined) throw new Error("seedWorkspace: the planner received no copy");
  // The broadcast answers before it delivers: each copy's send runs after the answer
  // (`broadcasts.go#sendBroadcast`), and a reply to a copy whose send is still pending marks it
  // sent with no envelope, which the send can then no longer record. So the Planner replies once
  // every copy's send has settled, and each copy keeps the envelope its send returned, on every
  // run alike.
  await awaitFact({
    boundMs,
    fact: "seedWorkspace: every copy of the broadcast has settled its send",
    holds: (pending) => pending.length === 0,
    // A tenth of a second between reads, as the seed's other waits read.
    intervalMs: 100,
    read: async () =>
      ((await getBroadcast(broadcast.id, alice)).recipients ?? [])
        .filter((recipient) => recipient.message.deliveries?.[0]?.state === "pending")
        .map((recipient) => recipient.session_id),
    show: (pending) => `copies still pending for ${pending.join(", ")}`,
    signal,
  });
  await replyToMessageDelivery(
    plannerCopy.message.id,
    { attempt: 1, body: BROADCAST_REPLY },
    actor(sessionIds.planner)
  );

  // The rows the unfiltered Inbox read returns for alice once the seed has settled: the open asks
  // on open issues and documents, the snoozed one among them. Every issue here is alice's, and the
  // document's question waits on CORE's default assignee, alice too, so her default list is these.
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
  // Every caller reads the Inbox next, and it can list other rows for a moment after the writes
  // above answered: a 25 ms sampler read five wrong rows here about 230 ms before these five
  // stood (dispatch://INFRA-3052, comment 169c05c4-ab16-4a28-a470-e703dcee23ac). So the seed is
  // done only once these rows stand.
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
