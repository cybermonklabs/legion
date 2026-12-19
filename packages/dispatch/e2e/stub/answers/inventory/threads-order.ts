/** Inventory entries for `e2e/threads-order.stub.e2e.ts`: what the Inbox reads with the three
 *  threads of `states/threads-order.ts` on the reader's list, the decision block's thread drawn
 *  first and the ask's own thread on `CORE-2` opened by the row.
 *
 *  The entries of the read state (`threads-order`) serve both rows; the ask thread's read mark
 *  changes only the Inbox list's row and the ask's owner set, which the unread state
 *  (`threads-order-unread`) answers in entries of its own. The shell's reads and the one project
 *  are the smoke and layout families'. */
import { agentStates, agents } from "../builders/agents";
import { artifact, artifactBlocks, artifactText } from "../builders/artifacts";
import { askThread, issueAsks } from "../builders/asks";
import { meReplies } from "../builders/inbox";
import { issueDetail } from "../builders/issues";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import { threadsOrderReadState, threadsOrderUnreadState } from "../states/threads-order";
import { displayTree, type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";
import { textBlockComparisons } from "./layout-stress";

const alice = { kind: "user", id: "alice", proven: true } as const;

/** A reply's place in its thread, oldest first; each place's text is `threads-order-reply-<place>`,
 *  as `threads-order.ts#REPLIES` writes it. */
const PLACES = [1, 2, 3, 4, 5, 6] as const;
type Place = (typeof PLACES)[number];

/** One answered ask's thread: the fixed ids and times of its six replies, oldest first. */
interface AskTimes {
  readonly created: string;
  readonly answered: string;
  readonly followed: string;
  readonly replies: Readonly<Record<Place, readonly [id: string, at: string]>>;
}

/** `CORE-2`'s ask, written by the session and answered by the reader. */
const ASK: AskTimes = {
  created: "2026-12-04T18:11:32.03222Z",
  answered: "2026-12-04T18:11:32.039562Z",
  followed: "2026-12-04T18:11:32.03222Z",
  replies: {
    1: ["1ea04658-94be-4463-a76e-fd641bb9ab6d", "2026-12-04T18:11:32.047688Z"],
    2: ["428f23a9-01dd-48c8-b32d-cfc1bf2b6737", "2026-12-04T18:11:32.055043Z"],
    3: ["b5421612-0001-41aa-8540-6bcc96a53fdc", "2026-12-04T18:11:32.061819Z"],
    4: ["40d3a2cd-6375-43a7-ae79-3c1991366f7f", "2026-12-04T18:11:32.067251Z"],
    5: ["f02f1b9b-b215-4388-ab52-879ebdfe645b", "2026-12-04T18:11:32.072901Z"],
    6: ["66e4edd8-e512-4430-a3ca-649d785b23a4", "2026-12-04T18:11:32.078677Z"],
  },
};

/** `CORE-3`'s decision block, the block's ask answered by the reader. */
const BLOCK_ASK: AskTimes = {
  created: "2026-12-04T18:11:32.352146Z",
  answered: threadsOrderReadState.fixed.blockAnsweredAt,
  followed: "2026-12-04T18:11:32.485388Z",
  replies: {
    1: ["308d550c-d545-4546-ad46-cf44314b74c4", "2026-12-04T18:11:32.486398Z"],
    2: ["b34d544e-7262-46ea-864a-fa9d77b6823f", "2026-12-04T18:11:32.492419Z"],
    3: ["e71d39a5-28a1-473d-95df-580848dd62a8", "2026-12-04T18:11:32.498262Z"],
    4: ["7ab86e06-8fcb-4863-b2a9-2d999ddf2b52", "2026-12-04T18:11:32.503742Z"],
    5: ["02654503-1a6c-4630-889f-eccbb549f3d5", "2026-12-04T18:11:32.508777Z"],
    6: ["5d93298f-3ef8-40a5-8af8-e901ec2a29d7", "2026-12-04T18:11:32.514062Z"],
  },
};

/** The session's six replies in an ask's thread, oldest first. */
function replies(ids: IdMap, issueKey: string, askId: string, times: AskTimes) {
  return PLACES.map((place) => ({
    id: times.replies[place][0],
    issue_key: issueKey,
    artifact_id: null,
    author: { kind: "session" as const, id: ids.sessionId },
    ...textWithTree("body", `threads-order-reply-${place}`),
    anchor: null,
    reply_to: null,
    answers: null,
    ask_id: askId,
    turn: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    deleted_at: null,
    deleted_by: null,
    suggestion: null,
    created_at: times.replies[place][1],
    mentions: [],
    deliveries: [],
    reply_block: null,
  }));
}

/** The answer the reader gave, as the ask and its thread both carry it. */
function answerOf(label: string, tree: StubTreeName, at: string) {
  return { user: "alice", selected: [label], text: null, at, selected_trees: [displayTree(tree)] };
}

/** `CORE-2`'s ask as its own reads carry it. */
function askRow(ids: IdMap) {
  return {
    id: ids.askId,
    issue_key: ids.askIssue,
    artifact_id: null,
    block_id: null,
    author: { kind: "session" as const, id: ids.sessionId },
    kind: "question" as const,
    ...textWithTree("question", "threads-order-ask-question"),
    multiple: false,
    urgency: "med" as const,
    anchor: null,
    state: "answered" as const,
    opened_event_id: 11,
    created_at: ASK.created,
    referenced_by_count: 0,
    revision: 2,
    edited_at: null,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on_person: "alice",
    options: [
      { id: "b2", ...textWithTree("label", "polish-option-ship") },
      { id: "b3", ...textWithTree("label", "polish-option-hold") },
    ],
    answer: { id: "b4", ...answerOf("Ship", "polish-option-ship", ASK.answered) },
  };
}

/** `CORE-3`'s decision block's ask as its own reads carry it. */
function blockAskRow(ids: IdMap) {
  return {
    id: ids.blockAskId,
    issue_key: ids.blockIssue,
    artifact_id: null,
    block_id: "replay-window",
    block_artifact: { id: ids.blockSpecId, slug: "spec", primary: true },
    author: alice,
    kind: "question" as const,
    ...textWithTree("question", "threads-order-block-question"),
    multiple: false,
    urgency: "med" as const,
    anchor: null,
    state: "answered" as const,
    opened_event_id: 20,
    created_at: BLOCK_ASK.created,
    referenced_by_count: 0,
    revision: 2,
    edited_at: null,
    asked_of: null,
    asked_of_by: null,
    asked_of_at: null,
    waiting_on_person: "alice",
    options: [
      { id: "b2", ...textWithTree("label", "threads-order-option-hour") },
      { id: "b3", ...textWithTree("label", "threads-order-option-day") },
    ],
    answer: {
      id: "b4",
      ...answerOf("The last hour", "threads-order-option-hour", BLOCK_ASK.answered),
    },
  };
}

const threadParts = {
  edits: [],
  claimant: null,
  route: null,
  route_status: null,
  route_holder: null,
  route_status_reason: null,
};

/** What the page reads of an ask's thread to draw its six replies, its fold and its box: each
 *  reply's text and tree, and the question and the answer above them. */
const THREAD_COMPARE = [
  { kind: "value", pointer: "/ask/id" },
  { kind: "value", pointer: "/ask/state" },
  { kind: "value", pointer: "/ask/question" },
  { kind: "value", pointer: "/ask/question_tree" },
  { kind: "value", pointer: "/ask/options/0/label_tree" },
  { kind: "value", pointer: "/ask/options/1/label_tree" },
  { kind: "value", pointer: "/ask/answer/selected" },
  { kind: "value", pointer: "/ask/answer/selected_trees" },
  { kind: "value", pointer: "/answers/0/selected_trees" },
  { kind: "length", pointer: "/replies" },
  ...PLACES.map((place) => ({ kind: "value", pointer: `/replies/${place - 1}/body` }) as const),
  ...PLACES.map(
    (place) => ({ kind: "value", pointer: `/replies/${place - 1}/body_tree` }) as const
  ),
] as const;

const THREAD_MINTED = [
  "/ask/created_at",
  "/ask/opened_event_id",
  "/ask/answer/at",
  "/answers/0/at",
  "/followers/0/since",
  ...PLACES.map((place) => `/replies/${place - 1}/created_at`),
];

/** The Inbox's row of `CORE-2`'s ask thread, read through the reply the state names. */
function askListRow(ids: IdMap, readThrough: Place, unread: number) {
  const [replyId, replyAtTime] = ASK.replies[6];
  return {
    thread_id: ids.askId,
    kind: "ask" as const,
    ask_type: "question" as const,
    ref: `/issues/${ids.askIssue}/asks/${ids.askId}`,
    issue: { key: ids.askIssue, title: "Lease handover" },
    resolved_priority: null,
    priority_from: null,
    project: "CORE",
    ...textWithTree("subject", "threads-order-ask-question"),
    reply: {
      id: replyId,
      kind: "reply" as const,
      author: { kind: "session" as const, id: ids.sessionId },
      first_line: "Reply 6 about the replay budget.",
      created_at: replyAtTime,
    },
    root_author: { kind: "session" as const, id: ids.sessionId },
    read_through: ASK.replies[readThrough][1],
    unread: true,
    unread_count: unread,
    version: 6,
  };
}

/** The Inbox's row of `CORE-3`'s decision block thread, read through the reader's answer. */
function blockListRow(ids: IdMap) {
  const [replyId, replyAtTime] = BLOCK_ASK.replies[6];
  return {
    thread_id: ids.blockAskId,
    kind: "ask" as const,
    ask_type: "decision" as const,
    ref: `/issues/${ids.blockIssue}/asks/${ids.blockAskId}`,
    issue: { key: ids.blockIssue, title: "Replay window" },
    resolved_priority: null,
    priority_from: null,
    project: "CORE",
    ...textWithTree("subject", "threads-order-block-question"),
    reply: {
      id: replyId,
      kind: "reply" as const,
      author: { kind: "session" as const, id: ids.sessionId },
      first_line: "Reply 6 about the replay budget.",
      created_at: replyAtTime,
    },
    root_author: alice,
    read_through: BLOCK_ASK.answered,
    unread: true,
    unread_count: 6,
    version: 6,
  };
}

/** The Inbox's row of `CORE-1`'s comment thread, read through the reader's own root. */
function commentListRow(ids: IdMap) {
  return {
    thread_id: ids.commentId,
    kind: "comment" as const,
    ref: `/issues/${ids.commentIssue}/comments/${ids.commentId}`,
    issue: { key: ids.commentIssue, title: "Replay budget" },
    resolved_priority: null,
    priority_from: null,
    project: "CORE",
    ...textWithTree("subject", "threads-order-root"),
    reply: {
      id: "b0a60d95-ff4c-463c-a678-d12c06f7e552",
      kind: "reply" as const,
      author: { kind: "session" as const, id: ids.sessionId },
      first_line: "Reply 6 about the replay budget.",
      created_at: "2026-12-04T18:11:32.01458Z",
    },
    root_author: alice,
    read_through: "2026-12-04T18:11:31.958763Z",
    unread: true,
    unread_count: 6,
    anchor: {
      artifact_id: ids.commentSpecId,
      block_id: ids.commentBlockId,
      mark_id: ids.commentId,
      version: 1,
      quote: "replays the ledger",
      orphaned: false,
    },
    version: 6,
  };
}

/** `CORE-3`'s spec, at the version the settlement of the block's answer saved. */
function blockSpec(ids: IdMap) {
  return artifact({
    id: ids.blockSpecId,
    issue_key: ids.blockIssue,
    ref_key: `${ids.blockIssue}/spec`,
    created_by: alice,
    created_at: "2026-12-04T18:11:32.087041Z",
    versions: [
      {
        number: 1,
        named: false,
        summary: null,
        authors: [alice],
        created_at: "2026-12-04T18:11:32.086602Z",
        size: 192,
      },
      {
        number: 2,
        named: false,
        summary: null,
        authors: [alice],
        created_at: "2026-12-04T18:11:32.735396Z",
        size: 271,
      },
    ],
    approval: { state: "draft", latest_version: 2, carries_version: null },
  }).body;
}

const SPEC_MINTED = ["/created_at", "/versions/0/created_at", "/versions/1/created_at"];

/** The block's paragraph and list blocks as the server splits its spec; only the decision block's
 *  id is the seed's own, the rest are minted. */
const BLOCK = { references: { comments: 0, asks: 0 }, embedding: "none" as const };

export const threadsOrderAgents = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-agents",
  answer: (ids) =>
    agents([
      {
        session_id: ids.sessionId,
        title: "Release bot",
        dir: "",
        machine_id: "",
        host: "",
        roles: [],
        capabilities: ["aside", "btw", "steer"],
        last_seen: 1796407892927,
        state: "live",
        open_asks: 0,
        last_activity: "2026-12-04T18:11:32.513066Z",
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/session_id" },
    { kind: "value", pointer: "/0/title" },
    { kind: "value", pointer: "/0/state" },
    { kind: "value", pointer: "/0/capabilities" },
  ],
  minted: ["/0/last_seen", "/0/last_activity"],
  path: "/api/v1/agents",
});

/** The state of the Inbox's session, which its replies' names read: live, with no `last_seen`. */
export const threadsOrderAgentStates = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-agent-states",
  answer: (ids) =>
    agentStates({
      items: [
        {
          session_id: ids.sessionId,
          title: "Release bot",
          dir: "",
          machine_id: "",
          host: "",
          roles: [],
          capabilities: ["aside", "btw", "steer"],
          state: "live",
          last_seen: null,
        },
      ],
      total: 1,
    }),
  compare: [
    { kind: "length", pointer: "/items" },
    { kind: "value", pointer: "/total" },
    { kind: "value", pointer: "/items/0/session_id" },
    { kind: "value", pointer: "/items/0/title" },
    { kind: "value", pointer: "/items/0/state" },
    { kind: "value", pointer: "/items/0/capabilities" },
  ],
  path: "/api/v1/agents/states",
  query: (ids) => ({ id: ids.sessionId }),
});

export const threadsOrderBlockSpec = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-block-spec",
  answer: (ids) => artifact(blockSpec(ids)),
  compare: [
    { kind: "value", pointer: "/id" },
    { kind: "value", pointer: "/issue_key" },
    { kind: "value", pointer: "/primary" },
    { kind: "length", pointer: "/versions" },
    { kind: "value", pointer: "/approval" },
  ],
  minted: SPEC_MINTED,
  path: (ids) => `/api/v1/artifacts/${ids.blockSpecId}`,
});

/** The kept markdown's block ranges were measured with `BLOCK_ASK.answered`'s six fractional
 *  digits. UTC timestamps are ASCII, so their length difference is also their byte difference:
 *  the ask's end and every range after its opener move by that difference. Tokens exclude
 *  server-owned attributes (`pmdoc/token.go`), so they do not change with the answer time. */
function blockSpecBlocks(ids: IdMap) {
  const delta = ids.blockAnsweredAt.length - BLOCK_ASK.answered.length;
  return artifactBlocks([
    {
      id: "594d99f2-0f57-4ac2-82e3-05a097b246bb",
      type: "heading",
      from: 0,
      to: 15,
      token: "sha256:f18f082b845ec948b63d8325c0f13066318ee4c307bba6f206c7dac472bc18d1",
      ...BLOCK,
    },
    {
      id: "70230b91-36b3-4959-b1bb-d4236f17ebcf",
      type: "paragraph",
      from: 17,
      to: 63,
      token: "sha256:fe6c355434b1badb46b63801dc22f1b8436b1dbe785bb170db16a097486592e5",
      ...BLOCK,
    },
    {
      id: "replay-window",
      type: "ask",
      from: 65,
      to: 270 + delta,
      token: "sha256:beb517d980a508e9b30e480859d34fb557b1a417134323ee3e8b3da99ace022a",
      references: { comments: 0, asks: 0 },
      attributes: [
        { name: "urgency", value: "med", kind: "enum" },
        { name: "multiple", value: "false", kind: "bool" },
        { name: "state", value: "answered", kind: "enum" },
        { name: "answered_by", value: "alice", kind: "actor" },
        { name: "answered_at", value: ids.blockAnsweredAt, kind: "timestamp" },
      ],
      embedding: "none",
    },
    {
      id: "ef7a402b-c0e5-4aed-909b-f64b4984babf",
      type: "paragraph",
      from: 198 + delta,
      to: 234 + delta,
      token: "sha256:70528565e0a42591cedb84fd3ecdfc215f18bc5558956a8cbff545d23afc19c1",
      ...BLOCK,
    },
    {
      id: "1e140c52-786d-4f8a-b674-d5ad4593ee22",
      type: "bullet_list",
      from: 236 + delta,
      to: 266 + delta,
      token: "sha256:0d1b86ac5a0d972926b4341d08bf1864eb7394b004b2b95542d1140c4b909058",
      ...BLOCK,
    },
    {
      id: "ccee3dc6-78a9-43b7-993d-c91bf9f2a3e0",
      type: "paragraph",
      from: 238 + delta,
      to: 251 + delta,
      token: "sha256:f73e308f5bbd719df5a7d7959b6bfbe60515de9a7d8a04ca3725fcc721db5b8d",
      ...BLOCK,
    },
    {
      id: "557d34f0-a14a-4761-af9a-dffa5c6fb012",
      type: "paragraph",
      from: 254 + delta,
      to: 266 + delta,
      token: "sha256:cea8250b5ab685c71016ad1be9180a6af3e6166ee2a79ed77fc6b61892df9fa7",
      ...BLOCK,
    },
  ]);
}

export const threadsOrderBlockSpecBlocks = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-block-spec-blocks",
  answer: blockSpecBlocks,
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/2/id" },
    { kind: "value", pointer: "/2/type" },
    { kind: "value", pointer: "/2/attributes/2" },
  ],
  path: (ids) => `/api/v1/artifacts/${ids.blockSpecId}/blocks`,
});

/** The normalized text and its Go-generated DisplayLatest tree. */
function blockSpecText(ids: IdMap) {
  return {
    asks: [
      {
        block_id: "replay-window",
        state: "answered" as const,
        answered_by: "alice",
        answered_at: ids.blockAnsweredAt,
        selected: ["The last hour"],
      },
    ],
    ...textWithTree("markdown", "threads-order-block-spec"),
    token: "sha256:0454703ddf84bcf81df4175a5089181cabeba52c47de0a4d4305f6d3f39e760c",
    unsettled: false,
    version: 2,
  };
}

const BLOCK_SPEC_COMPARISONS = textBlockComparisons(
  blockSpecBlocks(threadsOrderReadState.fixed).body,
  (block) => block.id === "replay-window"
);

/** The decision card's combined read sends no Dispatch-Asks header, so its markdown keeps the
 *  answer's attributes. DisplayLatest strips those valid server-owned attributes
 *  (`pmdoc/display.go#displayModeSteps`), so the normalized text's generated tree is also this
 *  kept text's tree; only the markdown and the block ranges need the runtime answer time. */
export const threadsOrderBlockSpecTextWithBlocks = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-block-spec-text-with-blocks",
  answer: (ids) => {
    const text = blockSpecText(ids);
    return artifactText({
      ...text,
      markdown: text.markdown.replace(
        'multiple="false"}',
        `multiple="false" state="answered" answered_by="alice" answered_at="${ids.blockAnsweredAt}"}`
      ),
      blocks: blockSpecBlocks(ids).body,
    });
  },
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/asks" },
    { kind: "value", pointer: "/token" },
    { kind: "value", pointer: "/unsettled" },
    { kind: "value", pointer: "/version" },
    ...BLOCK_SPEC_COMPARISONS.compare,
  ],
  minted: BLOCK_SPEC_COMPARISONS.minted,
  path: (ids) => `/api/v1/artifacts/${ids.blockSpecId}/text`,
  query: { blocks: "true" },
});

export const threadsOrderBlockSpecText = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-block-spec-text",
  answer: (ids) => artifactText(blockSpecText(ids)),
  compare: [
    { kind: "value", pointer: "/markdown" },
    { kind: "value", pointer: "/markdown_tree" },
    { kind: "value", pointer: "/version" },
    { kind: "value", pointer: "/asks/0/block_id" },
    { kind: "value", pointer: "/asks/0/selected" },
  ],
  minted: ["/token", "/asks/0/answered_at"],
  path: (ids) => `/api/v1/artifacts/${ids.blockSpecId}/text`,
  headers: READS_ASKS,
});

export const threadsOrderBlockAsk = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-block-ask",
  answer: (ids) =>
    askThread({
      ask: blockAskRow(ids),
      replies: replies(ids, ids.blockIssue, ids.blockAskId, BLOCK_ASK),
      answers: [answerOf("The last hour", "threads-order-option-hour", BLOCK_ASK.answered)],
      followers: [{ session_id: ids.sessionId, since: BLOCK_ASK.followed }],
      ...threadParts,
    }),
  compare: [...THREAD_COMPARE, { kind: "value", pointer: "/ask/block_id" }],
  minted: THREAD_MINTED,
  path: (ids) => `/api/v1/asks/${ids.blockAskId}`,
});

export const threadsOrderAsk = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-ask",
  answer: (ids) =>
    askThread({
      ask: askRow(ids),
      replies: replies(ids, ids.askIssue, ids.askId, ASK),
      answers: [answerOf("Ship", "polish-option-ship", ASK.answered)],
      followers: [{ session_id: ids.sessionId, since: ASK.followed }],
      ...threadParts,
    }),
  compare: [...THREAD_COMPARE],
  minted: THREAD_MINTED,
  path: (ids) => `/api/v1/asks/${ids.askId}`,
});

export const threadsOrderBlockIssue = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-block-issue",
  answer: (ids) =>
    issueDetail({
      key: ids.blockIssue,
      number: 3,
      title: "Replay window",
      rank: "W",
      created_by: alice,
      created_at: "2026-12-04T18:11:32.086602Z",
      updated_at: "2026-12-04T18:11:32.735396Z",
      primary_artifact_id: ids.blockSpecId,
      last_seq: 10,
      comment_count: 6,
      artifacts: [blockSpec(ids)],
      referenced_by_count: 1,
    }),
  compare: [
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/title" },
    { kind: "value", pointer: "/needs" },
    { kind: "value", pointer: "/primary_artifact_id" },
    { kind: "value", pointer: "/comment_count" },
    { kind: "length", pointer: "/artifacts" },
    { kind: "length", pointer: "/open_asks" },
  ],
  minted: [
    "/created_at",
    "/updated_at",
    "/artifacts/0/created_at",
    "/artifacts/0/versions/0/created_at",
    "/artifacts/0/versions/1/created_at",
  ],
  path: (ids) => `/api/v1/issues/${ids.blockIssue}`,
});

export const threadsOrderBlockIssueAsks = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-block-issue-asks",
  answer: (ids) =>
    issueAsks([
      {
        ...blockAskRow(ids),
        last_reply: {
          author: { kind: "session", id: ids.sessionId },
          created_at: BLOCK_ASK.replies[6][1],
        },
      },
    ]),
  compare: [
    { kind: "length", pointer: "" },
    { kind: "value", pointer: "/0/id" },
    { kind: "value", pointer: "/0/block_id" },
    { kind: "value", pointer: "/0/state" },
    { kind: "value", pointer: "/0/question_tree" },
    { kind: "value", pointer: "/0/options/0/label_tree" },
    { kind: "value", pointer: "/0/options/1/label_tree" },
    { kind: "value", pointer: "/0/answer/selected_trees" },
  ],
  minted: ["/0/created_at", "/0/opened_event_id", "/0/answer/at", "/0/last_reply/created_at"],
  path: (ids) => `/api/v1/issues/${ids.blockIssue}/asks`,
  query: { state: "all" },
});

const LIST_ROW_MINTED = ["/read_through", "/reply/created_at"];

/** `CORE-2`'s ask in the owner set the ask's card reads its unread replies from. */
function askOwnerReplies(ids: IdMap, readThrough: Place, unread: number) {
  return meReplies({
    rows: [askListRow(ids, readThrough, unread)],
    total: 1,
    limit: 200,
    offset: 0,
    as_of: "2026-12-04T18:11:33.215907Z",
  });
}

const OWNER_COMPARE = [
  { kind: "value", pointer: "/total" },
  { kind: "value", pointer: "/rows/0/thread_id" },
  { kind: "value", pointer: "/rows/0/unread" },
  { kind: "value", pointer: "/rows/0/unread_count" },
  { kind: "value", pointer: "/rows/0/subject_tree" },
  { kind: "value", pointer: "/rows/0/ask_type" },
] as const;

const OWNER_MINTED = ["/as_of", ...LIST_ROW_MINTED.map((pointer) => `/rows/0${pointer}`)];

export const threadsOrderAskReplies = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-ask-replies",
  answer: (ids) => askOwnerReplies(ids, 4, 2),
  compare: OWNER_COMPARE,
  minted: OWNER_MINTED,
  path: "/api/v1/me/replies",
  query: (ids) => ({ issue: ids.askIssue, limit: "200" }),
});

export const threadsOrderUnreadAskReplies = defineGetEntry(threadsOrderUnreadState, {
  id: "threads-order-unread-ask-replies",
  answer: (ids) => askOwnerReplies(ids, 2, 4),
  compare: OWNER_COMPARE,
  minted: OWNER_MINTED,
  path: "/api/v1/me/replies",
  query: (ids) => ({ issue: ids.askIssue, limit: "200" }),
});

export const threadsOrderBlockReplies = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-block-replies",
  answer: (ids) =>
    meReplies({
      rows: [blockListRow(ids)],
      total: 1,
      limit: 200,
      offset: 0,
      as_of: "2026-12-04T18:11:32.894993Z",
    }),
  compare: OWNER_COMPARE,
  minted: OWNER_MINTED,
  path: "/api/v1/me/replies",
  query: (ids) => ({ issue: ids.blockIssue, limit: "200" }),
});

export const threadsOrderRepliesCount = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-replies-count",
  answer: (ids) =>
    meReplies({
      rows: [blockListRow(ids)],
      total: 3,
      limit: 1,
      offset: 0,
      as_of: "2026-12-04T18:11:32.751741Z",
    }),
  compare: [
    { kind: "value", pointer: "/total" },
    { kind: "value", pointer: "/limit" },
    { kind: "length", pointer: "/rows" },
    { kind: "value", pointer: "/rows/0/thread_id" },
    { kind: "value", pointer: "/rows/0/subject_tree" },
  ],
  minted: OWNER_MINTED,
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", limit: "1" },
});

/** The Inbox's list of the reader's threads: the decision block's, the ask's, the comment's. */
function inboxReplies(ids: IdMap, readThrough: Place, unread: number) {
  return meReplies({
    rows: [blockListRow(ids), askListRow(ids, readThrough, unread), commentListRow(ids)],
    total: 3,
    limit: 0,
    offset: 0,
    as_of: "2026-12-04T18:11:32.751495Z",
  });
}

const INBOX_COMPARE = [
  { kind: "value", pointer: "/total" },
  { kind: "length", pointer: "/rows" },
  ...[0, 1, 2].flatMap(
    (row) =>
      [
        { kind: "value", pointer: `/rows/${row}/thread_id` },
        { kind: "value", pointer: `/rows/${row}/kind` },
        { kind: "value", pointer: `/rows/${row}/unread_count` },
        { kind: "value", pointer: `/rows/${row}/subject_tree` },
      ] as const
  ),
  { kind: "value", pointer: "/rows/0/ask_type" },
  { kind: "value", pointer: "/rows/1/ask_type" },
] as const;

const INBOX_MINTED = [
  "/as_of",
  ...[0, 1, 2].flatMap((row) => LIST_ROW_MINTED.map((pointer) => `/rows/${row}${pointer}`)),
];

export const threadsOrderRepliesInbox = defineGetEntry(threadsOrderReadState, {
  id: "threads-order-replies-inbox",
  answer: (ids) => inboxReplies(ids, 4, 2),
  compare: INBOX_COMPARE,
  minted: INBOX_MINTED,
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", state: "inbox" },
});

export const threadsOrderUnreadRepliesInbox = defineGetEntry(threadsOrderUnreadState, {
  id: "threads-order-unread-replies-inbox",
  answer: (ids) => inboxReplies(ids, 2, 4),
  compare: INBOX_COMPARE,
  minted: INBOX_MINTED,
  path: "/api/v1/me/replies",
  query: { kind: "reply,agent", state: "inbox" },
});

export const threadsOrderInventory: readonly InventoryEntry[] = [
  threadsOrderAgents,
  threadsOrderAgentStates,
  threadsOrderBlockSpec,
  threadsOrderBlockSpecBlocks,
  threadsOrderBlockSpecTextWithBlocks,
  threadsOrderBlockSpecText,
  threadsOrderBlockAsk,
  threadsOrderAsk,
  threadsOrderBlockIssue,
  threadsOrderBlockIssueAsks,
  threadsOrderAskReplies,
  threadsOrderUnreadAskReplies,
  threadsOrderBlockReplies,
  threadsOrderRepliesCount,
  threadsOrderRepliesInbox,
  threadsOrderUnreadRepliesInbox,
];
