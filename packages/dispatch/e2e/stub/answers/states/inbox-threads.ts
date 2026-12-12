/** States of `e2e/inbox-threads.stub.e2e.ts`: the Inbox's Reply and Agent rows beside the
 *  reader's open asks.
 *
 *  - `inbox-threads-replies`: two questions waiting on the reader, one pending credential request,
 *    and three unread threads, a comment thread, an issue message and an Agent row, so the one
 *    Inbox count is six.
 *  - `inbox-threads-twelve`: `inbox-threads.ts#seedTwelve`, twelve rows of every kind and a Send
 *    the session took as a turn of its own, which is no row.
 *  - `inbox-threads-deleted-root`: one thread the reader wrote in, rooted on a note its author,
 *    whose login is longer than a phone is wide, then deleted.
 *
 *  The Inbox threads' rows are data the API refuses, so they come from the harness's seed helpers:
 *  each state writes its threads through `inbox-threads.ts`, as the file's seeds did. Every write
 *  follows the one before it, so the newest-first lists the rows read come in one order, run after
 *  run. */
import type { InboxRow } from "../../../../web/src/api/types";
import { defineState, type StateHarness } from "../types";

/** Ids a state reads back once its seed has run: the reply under each thread the reader's own
 *  list holds, by the thread's id. */
async function newestReplies(api: StateHarness["api"]): Promise<ReadonlyMap<string, string>> {
  const listed = await api.listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
  return new Map((listed.rows ?? []).map((row) => [row.thread_id, row.reply.id]));
}

function replyOf(replies: ReadonlyMap<string, string>, threadId: string): string {
  const reply = replies.get(threadId);
  if (reply === undefined) throw new Error(`the reader's Inbox lists no thread ${threadId}`);
  return reply;
}

export interface InboxThreadsRepliesScene {
  /** The comment thread's root, whose Reply row the Inbox lists. */
  readonly comment: string;
  /** What the one Inbox count says: two asks, one credential request and three threads. */
  readonly counted: number;
  /** The issue message thread's root. */
  readonly message: string;
}

/** The two questions on their own issues, by the issue's title. */
const QUESTION_TITLES = ["Ledger rollout", "Mirror retries"] as const;

/** The credential request the fake broker lists for the reader, as of `requestedAt`. */
function credentialRequest(requestedAt: string) {
  return {
    approve_url: "https://secrets.internal.example/approve/record-alice",
    approver: "alice",
    dispatch_scopes: null,
    identifiers: ["LEDGER_API_KEY"],
    kind: "agent_secret" as const,
    reason: "",
    record_id: "record-alice",
    requested_at: requestedAt,
    session: { enrollment: null, request: null },
  };
}

export const inboxThreadsRepliesState = defineState({
  id: "inbox-threads-replies",
  fixed: {
    sessionId: "019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01",
    ledgerIssue: "CORE-1",
    ledgerAsk: "b97e3197-461e-4105-8fa1-b6898898688c",
    mirrorIssue: "CORE-2",
    mirrorAsk: "da26ab9b-a1b4-4f33-9b56-7c3013d3ea0a",
    commentIssue: "CORE-3",
    comment: "8b06062a-dec4-4c01-975b-eae91ee1a2d8",
    commentReply: "00e46f48-7c67-4bca-a1c2-c4f32bad0478",
    messageIssue: "CORE-4",
    messageSpec: "eee81b84-920d-4c8f-b632-31efd27dddeb",
    message: "a9d59035-1e60-4a62-bc55-a23fabaa1ae7",
    messageReply: "25b14cde-dd8e-4c23-a7d6-41a1c14078bd",
    agentMessage: "81bb9944-dbae-4787-85d2-58fb812d7089",
    agentReply: "ca16c603-780f-46ef-90b3-741a1ca42ef0",
  },
  scene: (ids): InboxThreadsRepliesScene => ({
    comment: ids.comment,
    counted: 6,
    message: ids.message,
  }),
  make: async ({ agents, api, fakeBroker, inboxThreads }) => {
    const session = inboxThreads.THREAD_SESSION;
    await agents.setLiveSessions([session]);
    await api.createProject({ key: "CORE", name: "Core" });
    const questions: { issue: string; ask: string }[] = [];
    for (const title of QUESTION_TITLES) {
      const issue = await api.createIssue({ project: "CORE", title });
      const ask = await api.createAsk(
        issue.key,
        { question: `${title}: ship tonight?` },
        inboxThreads.asSession()
      );
      questions.push({ issue: issue.key, ask: ask.id });
    }
    const [ledger, mirror] = questions;
    if (ledger === undefined || mirror === undefined) throw new Error("a question was not made");
    await fakeBroker.setPendingCredentialRequests([credentialRequest(new Date().toISOString())]);
    const commentIssue = await api.createIssue({ project: "CORE", title: "Audit clock" });
    const comment = await inboxThreads.seedCommentThread(
      commentIssue.key,
      "Please fix the flaky clock test.",
      "Done: the clock test is green."
    );
    const messageIssue = await api.createIssue({ project: "CORE", title: "Build status" });
    const message = await inboxThreads.seedMessageThread(
      messageIssue.key,
      "Where is the nightly build?",
      "On the mirror, replaying."
    );
    const agentMessage = await inboxThreads.seedAgentThread({
      body: "What is the rollout status?",
      replies: ["Green."],
    });
    const replies = await newestReplies(api);
    return {
      sessionId: session.session_id,
      ledgerIssue: ledger.issue,
      ledgerAsk: ledger.ask,
      mirrorIssue: mirror.issue,
      mirrorAsk: mirror.ask,
      commentIssue: commentIssue.key,
      comment,
      commentReply: replyOf(replies, comment),
      messageIssue: messageIssue.key,
      messageSpec: messageIssue.primary_artifact_id,
      message,
      messageReply: replyOf(replies, message),
      agentMessage,
      agentReply: replyOf(replies, agentMessage),
    };
  },
});

/** `inbox-threads.ts#Twelve`, the scene the Type filter row reads. */
export interface InboxThreadsTwelveScene {
  readonly accepted: string;
  readonly agents: readonly string[];
  readonly askThread: string;
  readonly listed: number;
  readonly replies: readonly string[];
}

/** The rows of `kind` the Inbox lists, oldest first: `listInbox` answers newest first, and the
 *  seed writes them one after another, so no two tie. */
function oldestFirst(inbox: readonly InboxRow[], match: (row: InboxRow) => boolean): InboxRow[] {
  return inbox.filter(match).reverse();
}

export const inboxThreadsTwelveState = defineState({
  id: "inbox-threads-twelve",
  fixed: {
    sessionId: "019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01",
    leaseIssue: "CORE-1",
    leaseAsk: "3e521340-99f8-4425-8586-2e984d4c3343",
    retryIssue: "CORE-2",
    retryAsk: "31f8c067-6734-4b31-8a16-8fad2504e87f",
    decisionIssue: "CORE-3",
    decisionSpec: "6f458fd1-ae78-4dcd-935f-c2d7349a3de1",
    decisionAsk: "e9c0d982-e338-4041-9a20-f99600f640ed",
    runbookIssue: "CORE-4",
    runbookSpec: "3f62e8df-7429-45c5-92a0-a209740c415a",
    runbookApproval: "23b38b75-fad7-4576-a03d-c9e8b1d450fa",
    clockIssue: "CORE-5",
    clockSpec: "b8958150-532f-454f-9b48-3daf59bf8ed6",
    clockApproval: "aa00fae0-7e22-4d02-b0c6-e5e5bd42b8b8",
    auditIssue: "CORE-6",
    auditComment: "cc81fa2c-85e9-455d-bd4e-5a1df75a584f",
    auditReply: "3f04def4-5090-48c6-8b41-4b33bdfa3c38",
    renewalIssue: "CORE-7",
    renewalSpec: "b01d42c4-b6b5-4a00-bb20-4114cb8fdef8",
    renewalComment: "0a5a86c9-68eb-4b09-8cf9-5ef49424efaf",
    renewalReply: "262ac472-0d6d-44a9-9361-5aa5b77027d4",
    buildIssue: "CORE-8",
    buildSpec: "2fffeacd-833d-4d97-90ed-3b6fd90242a2",
    buildMessage: "f1e3a757-b1a8-463a-bc19-24d359cccb50",
    buildReply: "98923411-d7de-4ad1-a36a-836540ec463d",
    windowIssue: "CORE-9",
    askThread: "2ffe8400-8050-47c3-9e39-3f1818495138",
    askReply: "200c6d9e-3308-492d-a7ae-6bec5aca1800",
    statusMessage: "17709986-db0a-4c46-bf2b-d3c61d3afe61",
    statusReply: "bab6a2e0-2b8c-45b6-8478-c2844d6fca52",
    broadcastMessage: "0101136d-1e9a-4ea2-9ee0-5dc75c378ab2",
    broadcastId: "abf09879-fdc4-4581-88ee-62c898cc80bf",
    broadcastReply: "13c136bf-9a4b-498d-b73f-36a64010a451",
    steerMessage: "97ea5fb3-4202-4323-b168-55fbc1d78bc7",
    steerReply: "91fa8561-75ce-4369-a43e-96407e724775",
    accepted: "8df928f1-3668-4d1d-9a89-8016beeb4546",
    acceptedReply: "176f3c60-4f18-4b38-9902-36bab4f87d2f",
  },
  scene: (ids): InboxThreadsTwelveScene => ({
    accepted: ids.accepted,
    agents: [ids.statusMessage, ids.broadcastMessage, ids.steerMessage],
    askThread: ids.askThread,
    listed: 12,
    replies: [ids.auditComment, ids.renewalComment, ids.buildMessage, ids.askThread],
  }),
  make: async ({ api, inboxThreads }) => {
    const twelve = await inboxThreads.seedTwelve();
    const [audit, renewal, build, window] = twelve.replies;
    const [status, broadcast, steer] = twelve.agents;
    if (
      audit === undefined ||
      renewal === undefined ||
      build === undefined ||
      window === undefined ||
      status === undefined ||
      broadcast === undefined ||
      steer === undefined
    ) {
      throw new Error("the twelve-row seed made fewer threads than it names");
    }
    const inbox = await api.getInbox();
    const [lease, retry] = oldestFirst(inbox, (row) => row.kind === "question" && !row.block_id);
    const [decision] = oldestFirst(inbox, (row) => row.block_id !== null);
    const [runbook, clock] = oldestFirst(inbox, (row) => row.kind === "approval");
    const decisionSpec = decision?.block_artifact?.id;
    const runbookSpec = runbook?.approval?.artifact_id;
    const clockSpec = clock?.approval?.artifact_id;
    if (
      lease?.issue_key == null ||
      retry?.issue_key == null ||
      decision?.issue_key == null ||
      runbook?.issue_key == null ||
      clock?.issue_key == null ||
      decisionSpec === undefined ||
      runbookSpec === undefined ||
      clockSpec === undefined
    ) {
      throw new Error("the Inbox lists other asks than the twelve-row seed made");
    }
    const listed = await api.listMyReplies({ kind: ["reply", "agent"], state: "inbox" });
    const rows = new Map((listed.rows ?? []).map((row) => [row.thread_id, row]));
    const issueOf = (threadId: string): string => {
      const row = rows.get(threadId);
      const key = row !== undefined && "issue" in row ? row.issue?.key : undefined;
      if (key === undefined) throw new Error(`the reader's Inbox lists no thread ${threadId}`);
      return key;
    };
    const replies = new Map([...rows].map(([id, row]) => [id, row.reply.id]));
    const exchanges = await api.listAgentMessages(inboxThreads.THREAD_SESSION.session_id);
    const exchange = (id: string) => exchanges.find((held) => held.message.id === id);
    const acceptedReply = exchange(twelve.accepted)?.replies?.[0]?.id;
    const broadcastId = exchange(broadcast)?.message.broadcast_id;
    if (acceptedReply === undefined || broadcastId == null) {
      throw new Error("the session's exchanges hold no reply to the Send or no broadcast");
    }
    return {
      sessionId: inboxThreads.THREAD_SESSION.session_id,
      leaseIssue: lease.issue_key,
      leaseAsk: lease.id,
      retryIssue: retry.issue_key,
      retryAsk: retry.id,
      decisionIssue: decision.issue_key,
      decisionSpec,
      decisionAsk: decision.id,
      runbookIssue: runbook.issue_key,
      runbookSpec,
      runbookApproval: runbook.id,
      clockIssue: clock.issue_key,
      clockSpec,
      clockApproval: clock.id,
      auditIssue: issueOf(audit),
      auditComment: audit,
      auditReply: replyOf(replies, audit),
      renewalIssue: issueOf(renewal),
      renewalSpec: (await api.getIssue(issueOf(renewal))).primary_artifact_id,
      renewalComment: renewal,
      renewalReply: replyOf(replies, renewal),
      buildIssue: issueOf(build),
      buildSpec: (await api.getIssue(issueOf(build))).primary_artifact_id,
      buildMessage: build,
      buildReply: replyOf(replies, build),
      windowIssue: issueOf(window),
      askThread: window,
      askReply: replyOf(replies, window),
      statusMessage: status,
      statusReply: replyOf(replies, status),
      broadcastMessage: broadcast,
      broadcastId,
      broadcastReply: replyOf(replies, broadcast),
      steerMessage: steer,
      steerReply: replyOf(replies, steer),
      accepted: twelve.accepted,
      acceptedReply,
    };
  },
});

/** The login of the person who wrote the thread's root and then deleted it: longer than any row
 *  of a phone can hold, and named whole by the deleted line. */
export const LONG_LOGIN = "maximiliana-featherstonehaugh-cholmondeley-worthington-smythe";

export interface InboxThreadsDeletedRootScene {
  /** The deleted root, whose Reply row the Inbox lists. */
  readonly root: string;
}

export const inboxThreadsDeletedRootState = defineState({
  id: "inbox-threads-deleted-root",
  fixed: {
    issue: "CORE-1",
    root: "7c6c1c3c-5965-46d8-a092-add205a2f9c4",
    reply: "9375b1a3-b6ad-4ac3-98f0-9aee5e92c60f",
  },
  scene: (ids): InboxThreadsDeletedRootScene => ({ root: ids.root }),
  make: async ({ agents, api, inboxThreads }) => {
    await agents.setLiveSessions([inboxThreads.THREAD_SESSION]);
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Mirror replay" });
    const root = await api.createComment(
      issue.key,
      { body: "The mirror replay note, soon withdrawn." },
      { login: LONG_LOGIN }
    );
    await api.createComment(issue.key, { body: "Which mirror?", reply_to: root.id });
    const reply = await api.createComment(
      issue.key,
      { body: "The nightly one.", reply_to: root.id },
      { login: LONG_LOGIN }
    );
    await api.deleteComment(root.id, { login: LONG_LOGIN });
    return { issue: issue.key, root: root.id, reply: reply.id };
  },
});
