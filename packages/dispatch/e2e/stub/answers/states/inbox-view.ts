/** State of `e2e/inbox-view.stub.e2e.ts`: the eleven rows of `inbox-view.ts#seedEveryField`, the
 *  Inbox the **View** menu and the **Filter** bar are read over.
 *
 *  It writes what the seed writes, in the seed's order, every title, text and field from
 *  `inbox-view-texts.ts`, its threads through `inbox-threads.ts` as the seed does (the Inbox
 *  threads' rows are a state the architect named among those made by the harness's seed helpers,
 *  dispatch://INFRA-7754/comment/decd676d-4384-407e-a63c-83df3333e96e). Every write follows the one
 *  before it, so no two rows tie on the times the lists order by. Then it reads back when each row
 *  was last written in, which is what **Sort by newest** orders by and what the scene hands the
 *  rows, as `inbox-view.ts#lastActivity` reads it. */
import {
  EVERY_FIELD_AGENT,
  EVERY_FIELD_APPROVAL,
  EVERY_FIELD_COMMENT,
  EVERY_FIELD_CORE,
  EVERY_FIELD_DECISION,
  EVERY_FIELD_DECISION_BLOCK,
  EVERY_FIELD_HANDED,
  EVERY_FIELD_HANDED_REPLY,
  EVERY_FIELD_MESSAGE,
  EVERY_FIELD_MIRROR,
  EVERY_FIELD_MIRROR_OWNER,
  EVERY_FIELD_QUESTIONS,
  EVERY_FIELD_READ,
  type EveryFieldIds,
  everyFieldQuestionText,
} from "../../../inbox-view-texts";
import { defineState, type StateHarness } from "../types";

/** What the rows read: the ids of the eleven rows, from which `inbox-view.ts#everyFieldRows` says
 *  what each row is, and when each was last written in, in the same order. */
export interface InboxViewScene {
  readonly ids: EveryFieldIds;
  readonly at: readonly string[];
}

/** The Inbox row of the decision block, once the server has indexed the block into an ask. */
async function indexedAsk(api: StateHarness["api"], blockId: string): Promise<string> {
  const deadline = Date.now() + 10_000;
  for (;;) {
    const row = (await api.getInbox()).find((candidate) => candidate.block_id === blockId);
    if (row !== undefined) return row.id;
    if (Date.now() > deadline) {
      throw new Error(`the decision block ${blockId} never reached the Inbox`);
    }
    await Bun.sleep(50);
  }
}

export const inboxViewState = defineState({
  id: "inbox-view",
  fixed: {
    sessionId: "019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01",
    ledgerIssue: "CORE-1",
    ledgerAsk: "165848f2-d60e-461f-945d-d2e9c072aecb",
    ledgerAt: "2026-12-04T17:57:15.05547Z",
    retriesIssue: "CORE-2",
    retriesAsk: "2f9079bd-04e9-4bdd-871d-bbe6628e8fa9",
    retriesAt: "2026-12-04T17:57:15.078604Z",
    leaseIssue: "CORE-3",
    leaseAsk: "f67e0e08-44b4-42a3-afca-0badb481ca4d",
    leaseReply: "5dee6caf-3e7e-41f2-aa9c-6d3d51870e13",
    leaseAt: "2026-12-04T17:57:15.116245Z",
    clockIssue: "CORE-4",
    clockAsk: "54e1eef0-2262-49af-8a95-567a83c4d859",
    clockAt: "2026-12-04T17:57:15.136472Z",
    replayIssue: "CORE-5",
    replayAsk: "f23161ba-77a2-4f43-89f1-c5bdf07230f2",
    replayAt: "2026-12-04T17:57:15.163116Z",
    decisionIssue: "CORE-6",
    decisionSpec: "2a9762a4-4f3b-4b0e-8d8c-4a60c55ec1cd",
    decisionAsk: "85793217-17d8-4bf9-a200-d07e9ed8724b",
    decisionAt: "2026-12-04T17:57:15.440535Z",
    approvalIssue: "CORE-7",
    approvalSpec: "fc769829-3fa4-463c-a182-3ba861753731",
    approvalAsk: "ce972916-8c7b-43e1-a30e-c53a520e1ef6",
    approvalAt: "2026-12-04T17:57:15.587718Z",
    commentIssue: "CORE-8",
    comment: "7478ea27-1d9a-4070-bc16-8f8e33563aca",
    commentReply: "8b42b4a6-a35f-484a-8588-4496be3d6813",
    commentAt: "2026-12-04T17:57:15.617604Z",
    messageIssue: "MIRROR-1",
    message: "e1fa1066-30d6-43d0-9929-ccff53f201cd",
    messageReply: "aa1d7f7c-a3f9-47f0-b378-dd9157851999",
    messageAt: "2026-12-04T17:57:15.638358Z",
    agentMessage: "d1999cb5-f8ab-4970-bd8e-5ef7f736f632",
    agentReply: "c19f1b52-7208-4796-8acf-066bd98d1ad5",
    agentAt: "2026-12-04T17:57:15.651492Z",
    readIssue: "CORE-9",
    readComment: "4d6f559a-4d6f-432b-a63b-3d8ccb63149b",
    readReply: "23cf372e-2b2d-41b5-824d-4b1c87b0e004",
    readAt: "2026-12-04T17:57:15.673882Z",
  },
  scene: (ids): InboxViewScene => ({
    ids: {
      questions: [
        { ask: ids.ledgerAsk, issue: ids.ledgerIssue },
        { ask: ids.retriesAsk, issue: ids.retriesIssue },
        { ask: ids.leaseAsk, issue: ids.leaseIssue },
        { ask: ids.clockAsk, issue: ids.clockIssue },
        { ask: ids.replayAsk, issue: ids.replayIssue },
      ],
      decision: { ask: ids.decisionAsk, issue: ids.decisionIssue },
      approval: { ask: ids.approvalAsk, issue: ids.approvalIssue },
      comment: { thread: ids.comment, issue: ids.commentIssue },
      message: { thread: ids.message, issue: ids.messageIssue },
      agent: ids.agentMessage,
      read: { thread: ids.readComment, issue: ids.readIssue },
    },
    at: [
      ids.ledgerAt,
      ids.retriesAt,
      ids.leaseAt,
      ids.clockAt,
      ids.replayAt,
      ids.decisionAt,
      ids.approvalAt,
      ids.commentAt,
      ids.messageAt,
      ids.agentAt,
      ids.readAt,
    ],
  }),
  make: async ({ agents, api, inboxThreads }) => {
    const asSession = inboxThreads.asSession();
    await agents.setLiveSessions([inboxThreads.THREAD_SESSION]);
    await api.createProject(EVERY_FIELD_CORE);
    await api.createProject(EVERY_FIELD_MIRROR, { login: EVERY_FIELD_MIRROR_OWNER });

    const questions: { ask: string; issue: string }[] = [];
    for (const [index, { assignee, priority, title, urgency }] of EVERY_FIELD_QUESTIONS.entries()) {
      const issue = await api.createIssue({ project: EVERY_FIELD_CORE.key, title });
      if (priority !== null) await api.patchIssue(issue.key, { priority });
      if (assignee !== "alice") await api.patchIssue(issue.key, { assignee });
      const ask = await api.createAsk(
        issue.key,
        { question: everyFieldQuestionText(title), ...(urgency === undefined ? {} : { urgency }) },
        asSession
      );
      questions.push({ ask: ask.id, issue: issue.key });
      if (index === EVERY_FIELD_HANDED) {
        await api.createComment(
          issue.key,
          { ask_id: ask.id, body: EVERY_FIELD_HANDED_REPLY, turn: "agent" },
          asSession
        );
      }
    }
    const [ledger, retries, lease, clock, replay] = questions;
    if (
      ledger === undefined ||
      retries === undefined ||
      lease === undefined ||
      clock === undefined ||
      replay === undefined
    ) {
      throw new Error("the state made fewer questions than the seed names");
    }

    const decisionIssue = await api.createIssue({
      project: EVERY_FIELD_CORE.key,
      spec: EVERY_FIELD_DECISION.spec,
      title: EVERY_FIELD_DECISION.title,
    });
    await api.patchIssue(decisionIssue.key, { priority: EVERY_FIELD_DECISION.priority });
    const decisionAsk = await indexedAsk(api, EVERY_FIELD_DECISION_BLOCK);

    const approvalIssue = await api.createIssue({
      project: EVERY_FIELD_CORE.key,
      spec: EVERY_FIELD_APPROVAL.spec,
      title: EVERY_FIELD_APPROVAL.title,
    });
    await api.patchIssue(approvalIssue.key, { priority: EVERY_FIELD_APPROVAL.priority });
    const approval = api.withOpenedAsk(
      await api.requestApproval(
        approvalIssue.primary_artifact_id,
        { summary: EVERY_FIELD_APPROVAL.summary },
        asSession
      )
    );

    const commentIssue = await api.createIssue({
      project: EVERY_FIELD_CORE.key,
      title: EVERY_FIELD_COMMENT.title,
    });
    await api.patchIssue(commentIssue.key, { priority: EVERY_FIELD_COMMENT.priority });
    const comment = await inboxThreads.seedCommentThread(
      commentIssue.key,
      EVERY_FIELD_COMMENT.root,
      EVERY_FIELD_COMMENT.reply
    );

    const messageIssue = await api.createIssue({
      project: EVERY_FIELD_MIRROR.key,
      title: EVERY_FIELD_MESSAGE.title,
    });
    const message = await inboxThreads.seedMessageThread(
      messageIssue.key,
      EVERY_FIELD_MESSAGE.root,
      EVERY_FIELD_MESSAGE.reply
    );

    const agentMessage = await inboxThreads.seedAgentThread({
      body: EVERY_FIELD_AGENT.body,
      replies: EVERY_FIELD_AGENT.replies,
    });

    const readIssue = await api.createIssue({
      project: EVERY_FIELD_CORE.key,
      title: EVERY_FIELD_READ.title,
    });
    const readComment = await inboxThreads.seedCommentThread(
      readIssue.key,
      EVERY_FIELD_READ.root,
      EVERY_FIELD_READ.reply
    );
    const unread = await api.listMyReplies({ state: "unread" });
    const readRow = (unread.rows ?? []).find((row) => row.thread_id === readComment);
    if (readRow === undefined) throw new Error("the thread to mark read was never listed");
    await api.markThreadRead(readComment, readRow.reply.created_at);

    // When each row was last written in: an ask's newest reply, else its asking; a thread's
    // newest reply.
    const asks = new Map((await api.getInbox()).map((row) => [row.id, row]));
    const askAt = (id: string): string => {
      const row = asks.get(id);
      if (row === undefined) throw new Error(`the Inbox lists no ask ${id}`);
      return row.last_reply?.created_at ?? row.created_at;
    };
    const leaseReply = asks.get(lease.ask)?.thread?.replies?.[0]?.id;
    if (leaseReply === undefined) throw new Error("the handed-back question holds no reply");
    const listed = await api.listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
    const threads = new Map((listed.rows ?? []).map((row) => [row.thread_id, row.reply]));
    const reply = (threadId: string) => {
      const newest = threads.get(threadId);
      if (newest === undefined) throw new Error(`the reader's Inbox lists no thread ${threadId}`);
      return newest;
    };
    return {
      sessionId: inboxThreads.THREAD_SESSION.session_id,
      ledgerIssue: ledger.issue,
      ledgerAsk: ledger.ask,
      ledgerAt: askAt(ledger.ask),
      retriesIssue: retries.issue,
      retriesAsk: retries.ask,
      retriesAt: askAt(retries.ask),
      leaseIssue: lease.issue,
      leaseAsk: lease.ask,
      leaseReply,
      leaseAt: askAt(lease.ask),
      clockIssue: clock.issue,
      clockAsk: clock.ask,
      clockAt: askAt(clock.ask),
      replayIssue: replay.issue,
      replayAsk: replay.ask,
      replayAt: askAt(replay.ask),
      decisionIssue: decisionIssue.key,
      decisionSpec: decisionIssue.primary_artifact_id,
      decisionAsk,
      decisionAt: askAt(decisionAsk),
      approvalIssue: approvalIssue.key,
      approvalSpec: approvalIssue.primary_artifact_id,
      approvalAsk: approval.ask.id,
      approvalAt: askAt(approval.ask.id),
      commentIssue: commentIssue.key,
      comment,
      commentReply: reply(comment).id,
      commentAt: reply(comment).created_at,
      messageIssue: messageIssue.key,
      message,
      messageReply: reply(message).id,
      messageAt: reply(message).created_at,
      agentMessage,
      agentReply: reply(agentMessage).id,
      agentAt: reply(agentMessage).created_at,
      readIssue: readIssue.key,
      readComment,
      readReply: reply(readComment).id,
      readAt: reply(readComment).created_at,
    };
  },
});
