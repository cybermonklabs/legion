import type { Actor, AskRead, IssueAskRow } from "../../api/types";
import type { ConversationNode, ConversationPage, NodeAnswer } from "./conversation-wire";

export const KEY = "CORE-1";
export const READER: Actor = { id: "alice", kind: "user" };
export const AGENT: Actor = { id: "7d3f9a52-1c4e-4b8a-9f61-2e5d8c0a4b17", kind: "session" };

export const IDS = {
  c1: "5b2f6c1d-8a47-4e93-b1c0-7d6e9f3a2b58",
  c2: "8e1a4d7c-2b95-4f60-a3d8-1c7b5e9f0a26",
  constraint: "3c9e2a7f-5d14-4b86-9e0a-6f1b8d4c7a39",
  post: "c-post-1",
  q1: "a-ask-1",
  q2: "a-ask-2",
  r1: "1f4a7c2e-9b36-4d58-8e1f-0a5c3b7d9e64",
  r2: "6a8d3f1b-4e72-4c95-b0a7-9d2e5c8f1b43",
  r3: "9c5b2e8a-7f13-4a69-8d4e-3b0f6a1c5d82",
  reply1: "c-reply-1",
  reply2: "c-reply-2",
} as const;

const parentOf = (node: ConversationNode): ConversationNode["parent"] => ({
  first_line: node.text.split("\n")[0] ?? "",
  id: node.id,
  kind: node.kind,
  supertag: node.supertag,
});

export function treeNode(
  partial: Partial<ConversationNode> & Pick<ConversationNode, "id" | "kind" | "text">,
  parent: ConversationNode | null = null
): ConversationNode {
  return {
    attributes: {},
    author: [AGENT],
    child_count: 0,
    made_at: "2026-12-20T10:00:00Z",
    parent: parent === null ? null : parentOf(parent),
    rank: "a0",
    role: "tree",
    state: "live",
    supertag: partial.kind,
    visibility: "project",
    ...partial,
  };
}

export function answered(
  node: ConversationNode,
  answer: Partial<NodeAnswer> = {}
): ConversationNode {
  const at = answer.at ?? "2026-12-20T11:00:00Z";
  return {
    ...node,
    answer: {
      at,
      by: READER,
      first_at: at,
      selected: [],
      text: "",
      ...answer,
    },
  };
}

export function changed(
  node: ConversationNode,
  change: Partial<ConversationNode>,
  parent?: ConversationNode
): ConversationNode {
  return {
    ...node,
    ...(parent === undefined ? {} : { parent: parentOf(parent) }),
    ...change,
    accepted: {
      attributes: node.attributes,
      text: node.text,
      ...(node.parent === null ? {} : { parent: { id: node.parent.id, kind: node.parent.kind } }),
      ...(node.serves === undefined ? {} : { serves: [...node.serves] }),
    },
    state: "proposed",
  };
}

export function conversationPage(
  nodes: readonly ConversationNode[],
  partial: Partial<ConversationPage> = {}
): ConversationPage {
  return {
    comments_before: null,
    converted: false,
    cursor: null,
    document_nodes: [],
    documents: null,
    issue: KEY,
    may_settle: true,
    may_write: true,
    nodes,
    remaining: null,
    tuples: [],
    view: "conversation",
    ...partial,
  };
}

export function sampleNodes(): ConversationNode[] {
  const q1 = answered(
    treeNode({
      id: IDS.q1,
      kind: "ask",
      made_at: "2026-12-20T10:00:00Z",
      text: "Where should a requirement stand in the tree: under the answer that caused it, or in a list of its own?",
    }),
    {
      selected: ["Under the answer"],
      text: "Under the answer. A reader should see the words that asked for each requirement, without opening a second page.",
    }
  );
  const r1 = treeNode(
    {
      id: IDS.r1,
      kind: "requirement",
      made_at: "2026-12-20T11:05:00Z",
      revision: "41",
      state: "proposed",
      text: "Each requirement stands under the answer or post that caused it.",
    },
    q1
  );
  const c1 = treeNode(
    {
      attributes: {
        negative_control: "Draw every requirement at the root of the tree: the test fails.",
        run: "bun run test:web web/src/features/conversation-tree",
        surface: "the Tree tab of an issue",
        when: "before_merge",
      },
      id: IDS.c1,
      kind: "check",
      made_at: "2026-12-20T11:06:00Z",
      revision: "44",
      serves: [`dispatch://requirement/${IDS.r1}`],
      state: "proposed",
      text: "The tree draws a requirement under its source answer.",
    },
    r1
  );
  const r2 = treeNode(
    {
      id: IDS.r2,
      kind: "requirement",
      made_at: "2026-12-20T11:08:00Z",
      revision: "47",
      state: "settled",
      text: "A rejected requirement stays drawn in its place until the page is loaded again.",
    },
    q1
  );
  const reply1 = treeNode(
    {
      author: [READER],
      id: IDS.reply1,
      kind: "comment",
      made_at: "2026-12-20T11:20:00Z",
      text: "And nothing on the page should move when I accept one.",
    },
    q1
  );
  const q2 = treeNode({
    id: IDS.q2,
    kind: "ask",
    made_at: "2026-12-21T09:00:00Z",
    text: "How wide should the map of the tree be on a laptop screen?",
  });
  const post = treeNode({
    author: [READER],
    id: IDS.post,
    kind: "comment",
    made_at: "2026-12-21T10:00:00Z",
    text: "The map on the left helps me find what waits for me. Keep it, and keep it quiet.",
  });
  const reply2 = treeNode(
    {
      id: IDS.reply2,
      kind: "comment",
      made_at: "2026-12-21T10:10:00Z",
      text: "Kept. The map lists each root of the tree and marks the ones that hold a proposal for you.",
    },
    post
  );
  const r3 = treeNode(
    {
      id: IDS.r3,
      kind: "requirement",
      made_at: "2026-12-21T10:12:00Z",
      revision: "52",
      state: "proposed",
      text: "The map marks each root that holds a proposal waiting for the reader.",
    },
    post
  );
  const c2 = treeNode(
    {
      attributes: {
        ci_check: "dispatch-web-unit",
        job: "web-unit",
        negative_control:
          "Leave the orange mark off a root whose proposal waits: the browser row fails on the missing mark.",
        procedure:
          "Open an issue with one proposal under a person's post.\nRead the map.\nAccept the proposal and read the map again.",
        program: "bun",
        runner: "linux-small",
        selector: "conversation-tree",
        subject: "the map of the tree",
        surface: "the map beside the Tree tab",
        time_limit: "5m",
        when: "after_merge",
        run: "bun run e2e:stub conversation-tree",
      },
      id: IDS.c2,
      kind: "check",
      made_at: "2026-12-21T10:14:00Z",
      revision: "55",
      serves: [`dispatch://requirement/${IDS.r3}`],
      state: "proposed",
      text: "A browser row reads the map before and after an Accept, and finds the mark only while the proposal waits.",
    },
    r3
  );
  const constraint = treeNode({
    author: [READER],
    id: IDS.constraint,
    kind: "constraint",
    made_at: "2026-12-22T08:00:00Z",
    text: "Nothing on the page moves when a row is selected, accepted or rejected.",
  });
  return [q1, reply1, r1, c1, r2, q2, post, reply2, r3, c2, constraint];
}

export function samplePage(partial: Partial<ConversationPage> = {}): ConversationPage {
  return conversationPage(sampleNodes(), partial);
}

const ASK_OPTIONS: Readonly<Record<string, readonly string[]>> = {
  [IDS.q1]: ["Under the answer", "In a list of its own"],
  [IDS.q2]: ["A narrow column", "A quarter of the screen"],
};

function askRowOf(node: ConversationNode, options: readonly string[] = []): IssueAskRow {
  const { answer } = node;
  return {
    anchor: null,
    answer:
      answer === undefined
        ? null
        : {
            at: answer.at ?? "",
            selected: [...answer.selected],
            text: answer.text,
            user: answer.by?.id ?? "",
          },
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: node.author[0] ?? AGENT,
    block_id: null,
    created_at: node.made_at ?? "2026-12-20T10:00:00Z",
    edited_at: null,
    id: node.id,
    issue_key: KEY,
    kind: "question",
    last_reply: null,
    multiple: false,
    options: options.map((label) => ({ label })),
    question: node.text,
    state: answer === undefined ? "open" : "answered",
    urgency: "med",
  };
}

export function sampleAsks(nodes: readonly ConversationNode[] = sampleNodes()): IssueAskRow[] {
  return nodes.flatMap((node) =>
    node.kind === "ask" ? [askRowOf(node, ASK_OPTIONS[node.id])] : []
  );
}

export function askReadOf(asks: readonly IssueAskRow[], id: string): AskRead | undefined {
  const ask = asks.find((row) => row.id === id);
  if (ask === undefined) return undefined;
  return {
    answers: [],
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
  };
}

export async function withShortWait<Value>(
  waitMs: number,
  shortMs: number,
  body: () => Promise<Value>
): Promise<{ readonly armed: number; readonly value: Value }> {
  const original = window.setTimeout;
  const realTimeout = original.bind(window);
  let armed = 0;
  window.setTimeout = ((handler: TimerHandler, delay?: number, ...rest: unknown[]) => {
    if (delay !== waitMs) return realTimeout(handler, delay, ...rest);
    armed += 1;
    return realTimeout(handler, shortMs, ...rest);
  }) as typeof window.setTimeout;
  let value: Value;
  try {
    value = await body();
  } finally {
    window.setTimeout = original;
  }
  return { armed, value };
}

export async function onShortWait<Value>(
  waitMs: number,
  shortMs: number,
  body: () => Promise<Value>
): Promise<Value> {
  const { armed, value } = await withShortWait(waitMs, shortMs, body);
  if (armed === 0) throw new Error(`nothing armed a wait of ${waitMs} ms`);
  return value;
}
