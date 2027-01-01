import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, waitFor, within } from "@testing-library/react";

import type { ReactNode } from "react";

import { api } from "../../api/client";
import type { Actor, IssueAskRow } from "../../api/types";
import { NO_NEAR_CARDS } from "../../lib/near-cards";
import { NoTooltips } from "../issue-page/NoTooltips";
import { shortDay } from "../issue-page/node-time";
import { NODE_STATE_WORDS } from "../issue-page/page-words";
import { quotableSelection } from "../threads/quote-reply";
import { answerRowId, assembleTree, rowIdOf } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { type RowHands, TreeRowItem } from "./TreeRow";
import {
  AGENT,
  answered,
  askReadOf,
  IDS,
  READER,
  sampleAsks,
  sampleNodes,
  treeNode,
} from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";

const HANDS: RowHands = {
  act: () => undefined,
  closeMenu: () => undefined,
  draft: () => undefined,
  leave: () => undefined,
  menuAct: () => undefined,
  quote: () => undefined,
  stopAnswer: () => undefined,
};

function drawn(
  node: ConversationNode,
  wrap: (node: ReactNode) => ReactNode,
  field: string | ((container: HTMLElement) => string),
  answering = false
): Promise<string> {
  const tree = assembleTree([node]);
  const row = tree.rows.get(rowIdOf("ask", node.id));
  if (row === undefined) throw new Error("the tree holds no question row");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      {wrap(
        <TreeRowItem
          answering={answering}
          draft=""
          editing={false}
          folded={false}
          hands={HANDS}
          asked={false}
          depth={0}
          here={false}
          menuItems={[]}
          menuOpen={false}
          issueKey="CORE-1"
          maySettle={false}
          mayWrite={answering}
          near={NO_NEAR_CARDS}
          note={undefined}
          parentNode={null}
          pending={false}
          position={1}
          row={row}
          selected={false}
          serves={[]}
          siblings={1}
          tabStop
        />
      )}
    </QueryClientProvider>
  );
  return waitFor(() => {
    const text =
      typeof field === "string"
        ? (view.container.querySelector(field)?.textContent ?? "")
        : field(view.container);
    expect(text).not.toBe("");
    return text;
  }).finally(() => view.unmount());
}

function drawnRow(
  nodes: ConversationNode[],
  id: string,
  selected = false,
  mayWrite = false
): RenderResult {
  const row = assembleTree(nodes).rows.get(id);
  if (row === undefined) throw new Error(`the tree holds no row ${id}`);
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <NoTooltips>
        <TreeRowItem
          answering={false}
          asked={false}
          depth={0}
          draft=""
          editing={false}
          folded={false}
          hands={HANDS}
          here={false}
          menuItems={[]}
          menuOpen={false}
          issueKey="CORE-1"
          maySettle={false}
          mayWrite={mayWrite}
          near={NO_NEAR_CARDS}
          note={undefined}
          parentNode={null}
          pending={false}
          position={1}
          row={row}
          selected={selected}
          serves={[]}
          siblings={1}
          tabStop
        />
      </NoTooltips>
    </QueryClientProvider>
  );
}

interface LabelWords {
  readonly labels: number;
  readonly kind: string;
  readonly kindSign: boolean;
  readonly author: string;
  readonly authorKind: string | null;
  readonly strong: boolean;
  readonly time: string;
  readonly state: string | null;
  readonly stateWords: string;
  readonly edited: boolean;
}

function labelWords(container: HTMLElement): LabelWords {
  const labels = container.querySelectorAll("[data-tree-label]");
  const label = labels[0];
  const text = (selector: string) => label?.querySelector(selector)?.textContent?.trim() ?? "";
  const author = label?.querySelector("[data-node-author]");
  const state = label?.querySelector("[data-node-state]");
  return {
    author: text("[data-node-author]"),
    authorKind: author?.getAttribute("data-author-kind") ?? null,
    edited: label?.querySelector("[data-node-edited]") != null,
    kind: text("[data-node-tag]"),
    kindSign: label?.querySelector("[data-node-tag] svg") != null,
    labels: labels.length,
    state: state?.getAttribute("data-node-state") ?? null,
    stateWords: state?.textContent?.trim() ?? "",
    strong: author?.querySelector(":scope > span")?.classList.contains("font-semibold") ?? false,
    time: text("[data-node-time]"),
  };
}

async function labelOf(
  nodes: ConversationNode[],
  id: string,
  expected: Partial<LabelWords>,
  { asks = [], maySettle = false, reader }: LabelSetting = {}
): Promise<LabelWords> {
  const row = assembleTree(nodes).rows.get(id);
  if (row === undefined) throw new Error(`the tree holds no row ${id}`);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (reader !== undefined) {
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: reader });
  }
  const listed = spyOn(api, "listIssueAsks").mockResolvedValue([...asks]);
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const states = spyOn(api, "listAgentStates").mockResolvedValue([] as never);
  const view = render(
    <QueryClientProvider client={client}>
      <NoTooltips>
        <TreeRowItem
          answering={false}
          asked={false}
          depth={0}
          draft=""
          editing={false}
          folded={false}
          hands={HANDS}
          here={false}
          issueKey="CORE-1"
          maySettle={maySettle}
          mayWrite={maySettle}
          menuItems={[]}
          menuOpen={false}
          near={NO_NEAR_CARDS}
          note={undefined}
          parentNode={null}
          pending={false}
          position={1}
          row={row}
          selected={false}
          serves={[]}
          siblings={1}
          tabStop
        />
      </NoTooltips>
    </QueryClientProvider>
  );
  try {
    const pick = () => {
      const words = labelWords(view.container);
      return Object.fromEntries(
        Object.keys(expected).map((key) => [key, words[key as keyof LabelWords]])
      );
    };
    await waitFor(() => expect(pick()).toEqual(expected), { timeout: 3_000 }).catch(() => {});
    return labelWords(view.container);
  } finally {
    view.unmount();
    listed.mockRestore();
    agents.mockRestore();
    states.mockRestore();
  }
}

interface LabelSetting {
  readonly asks?: readonly IssueAskRow[];
  readonly maySettle?: boolean;
  readonly reader?: string;
}

function authorOf(author: typeof AGENT, wrap: (node: ReactNode) => ReactNode): Promise<string> {
  return drawn(
    treeNode({ author: [author], id: IDS.q1, kind: "ask", text: "Which order?" }),
    wrap,
    "[data-tree-label] [data-node-author]"
  );
}

test("an answered question's label says only that it is answered, never the chosen option, which it would cut", async () => {
  const option = "A rather long option that the label cannot hold";
  const question = answered(
    treeNode({ author: [AGENT], id: IDS.q1, kind: "ask", text: "Which order?" }),
    { selected: [option] }
  );
  const label = await labelOf([question], rowIdOf("ask", IDS.q1), { state: "answered" });
  expect(label.stateWords).toBe("Answered");
  expect([label.kind, label.author, label.time, label.stateWords].join(" ")).not.toContain(option);
});

test("an option's description stands on its line after its label, and the option's accessible name holds both, as the ask card's does", async () => {
  const node = treeNode({ author: [AGENT], id: IDS.q1, kind: "ask", text: "When do we meet?" });
  const [ask] = sampleAsks([node]);
  if (ask === undefined) throw new Error("the fixture made no ask");
  const shaped = {
    ...ask,
    options: [{ description: "09:00 in my time zone", label: "Morning" }, { label: "Evening" }],
  };
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([shaped]);
  const thread = spyOn(api, "getAsk").mockResolvedValue(askReadOf([shaped], shaped.id) as never);
  try {
    const found = await drawn(
      node,
      (row) => <NoTooltips>{row}</NoTooltips>,
      (container) => {
        const radios = within(container);
        const morning = radios.queryAllByRole("radio", { name: "Morning 09:00 in my time zone" });
        if (morning.length === 0) return "";
        const evening = radios.queryAllByRole("radio", { name: "Evening" });
        const line = morning[0]
          ?.closest("label")
          ?.querySelector("[data-ask-option-description]")?.textContent;
        return `${morning.length},${evening.length},${line ?? ""}`;
      },
      true
    );
    expect(found).toBe("1,1, 09:00 in my time zone");
  } finally {
    asks.mockRestore();
    thread.mockRestore();
  }
});

test("an agent is named by the role word of its session's title, and an agent with no title is called an agent, never by its id", async () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const states = spyOn(api, "listAgentStates").mockResolvedValue([] as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  try {
    const page = (node: ReactNode) => <NoTooltips>{node}</NoTooltips>;
    const untitled = await authorOf(AGENT, page);
    expect(untitled).toContain("An agent");
    expect(untitled).not.toContain("session:");
    const titled = await authorOf({ ...AGENT, origin: { session_title: "Architect" } }, page);
    expect(titled).toBe("Architect");
    const role = await authorOf(
      { ...AGENT, origin: { session_title: "Legion builder · CORE-1 rows" } },
      page
    );
    expect(role).toBe("builder");
    const bare = await authorOf(AGENT, (node) => node);
    expect(bare).toContain("session:");
  } finally {
    agents.mockRestore();
    states.mockRestore();
    asks.mockRestore();
  }
});

const BOB: Actor = { id: "bob", kind: "user" };
const BUILDER: Actor = { ...AGENT, origin: { session_title: "Legion builder · CORE-1" } };
const MADE = "2026-12-20T10:00:00Z";
const LATER = "2026-12-21T09:00:00Z";
const POST = treeNode({ author: [READER], id: "c-plain", kind: "comment", text: "A thought." });
const ASKED = treeNode({ author: [BUILDER], id: IDS.q1, kind: "ask", text: "Which order?" });
const OWN_ASK = treeNode({ author: [READER], id: IDS.q1, kind: "ask", text: "Which order?" });

function waitingOn(nodes: ConversationNode[], turn: "agent" | "human"): IssueAskRow[] {
  return sampleAsks(nodes).map((ask) => ({ ...ask, waiting_on: turn }));
}

function under(partial: Partial<ConversationNode> & Pick<ConversationNode, "id" | "kind">) {
  return [POST, treeNode({ author: [BUILDER], text: "Rows keep their order.", ...partial }, POST)];
}

const LABEL_CASES: readonly (readonly [
  string,
  ConversationNode[],
  string,
  Partial<LabelWords>,
  LabelSetting?,
])[] = [
  [
    "an open question an agent asks the reader",
    [ASKED],
    rowIdOf("ask", IDS.q1),
    { author: "builder", authorKind: "agent", kind: "question", kindSign: true },
    { asks: waitingOn([ASKED], "human"), reader: READER.id },
  ],
  [
    "the same question, open",
    [ASKED],
    rowIdOf("ask", IDS.q1),
    { state: "unanswered", stateWords: "Open", time: shortDay(MADE) },
    { asks: waitingOn([ASKED], "human"), reader: READER.id },
  ],
  [
    "a question the reader asked back",
    [ASKED],
    rowIdOf("ask", IDS.q1),
    { state: "asked-back", stateWords: "Asked back" },
    { asks: waitingOn([ASKED], "agent"), reader: READER.id },
  ],
  [
    "the reader's own question, waiting on an agent",
    [OWN_ASK],
    rowIdOf("ask", IDS.q1),
    {
      author: "alice",
      authorKind: "person",
      state: "unanswered",
      stateWords: "Open",
      strong: true,
    },
    { asks: waitingOn([OWN_ASK], "agent"), reader: READER.id },
  ],
  [
    "a question declined by a person",
    [
      {
        ...ASKED,
        resolution: { at: LATER, by: BOB, kind: "declined", reason: "Out of scope." },
      },
    ],
    rowIdOf("ask", IDS.q1),
    { state: "declined", stateWords: `Declined by bob · ${shortDay(LATER)}` },
  ],
  [
    "an answer",
    [answered(ASKED, { by: BOB, text: "Oldest first." })],
    answerRowId(rowIdOf("ask", IDS.q1)),
    { author: "bob", authorKind: "person", kind: "", state: null, strong: false },
    { reader: READER.id },
  ],
  [
    "a person's post",
    [POST],
    rowIdOf("comment", "c-plain"),
    { author: "alice", kind: "", labels: 1, state: null, time: shortDay(MADE) },
  ],
  [
    "an agent's post",
    [treeNode({ author: [BUILDER], id: "c-agent", kind: "comment", text: "I read it." })],
    rowIdOf("comment", "c-agent"),
    { author: "builder", authorKind: "agent", kind: "", state: null },
  ],
  [
    "an edited post",
    [{ ...POST, edited_at: LATER }],
    rowIdOf("comment", "c-plain"),
    { edited: true },
  ],
  [
    "a requirement that waits for the reader",
    under({ id: IDS.r1, kind: "requirement", state: "proposed" }),
    rowIdOf("requirement", IDS.r1),
    { kind: "requirement", kindSign: true, labels: 1, state: "waits", stateWords: "Waits for you" },
    { maySettle: true },
  ],
  [
    "a requirement proposed to someone else",
    under({ id: IDS.r1, kind: "requirement", state: "proposed" }),
    rowIdOf("requirement", IDS.r1),
    { state: "proposed", stateWords: "Proposed" },
  ],
  [
    "an accepted requirement",
    under({ id: IDS.r1, kind: "requirement", state: "settled" }),
    rowIdOf("requirement", IDS.r1),
    { state: "settled", stateWords: "Accepted" },
  ],
  [
    "an overtaken requirement",
    under({ id: IDS.r1, kind: "requirement", state: "overtaken" }),
    rowIdOf("requirement", IDS.r1),
    { state: "overtaken", stateWords: "Overtaken" },
  ],
  [
    "a rejected requirement",
    under({
      id: IDS.r1,
      kind: "requirement",
      rejected_at: LATER,
      rejected_by: READER,
      state: "rejected",
    }),
    rowIdOf("requirement", IDS.r1),
    {
      kind: "requirement",
      state: "rejected",
      stateWords: `Rejected by alice · ${shortDay(LATER)}`,
    },
  ],
  [
    "an accepted check",
    under({ id: IDS.c1, kind: "check", state: "settled" }),
    rowIdOf("check", IDS.c1),
    { kind: "check", kindSign: true, state: "settled", stateWords: "Accepted" },
  ],
  [
    "a constraint, with its word and no sign",
    under({ id: "k-1", kind: "constraint", state: "settled" }),
    rowIdOf("constraint", "k-1"),
    { kind: "constraint", kindSign: false },
  ],
  [
    "a deleted post, never marked edited",
    [{ ...POST, deleted_at: LATER, deleted_by: BOB, edited_at: LATER, state: "deleted" }],
    rowIdOf("comment", "c-plain"),
    { edited: false, state: "deleted", stateWords: `Deleted by bob · ${shortDay(LATER)}` },
  ],
];

for (const [what, nodes, id, expected, setting] of LABEL_CASES) {
  test(`the label of ${what} draws its kind, author, day and state in one place`, async () => {
    const label = await labelOf(nodes, id, expected, setting);
    expect(
      Object.fromEntries(Object.keys(expected).map((key) => [key, label[key as keyof LabelWords]]))
    ).toEqual(expected);
  });
}

test("an accepted requirement keeps no Status row under its words, and a check keeps its Fails when", () => {
  const nodes = sampleNodes();
  for (const id of [rowIdOf("requirement", IDS.r1), rowIdOf("check", IDS.c1)]) {
    const view = drawnRow(nodes, id);
    try {
      const names = [...view.container.querySelectorAll("[data-tree-field]")].map((field) =>
        field.getAttribute("data-tree-field")
      );
      expect(names, id).not.toContain("Status");
      if (id.startsWith("check/")) expect(names, id).toContain(TREE_WORDS.fields.failsWhen);
    } finally {
      view.unmount();
    }
  }
});

function boxPaint(nodes: ConversationNode[], id: string, selected: boolean): string[] {
  const view = drawnRow(nodes, id, selected);
  try {
    const item = view.container.querySelector('[role="treeitem"]');
    if (item === null) throw new Error(`row ${id} drew no tree item`);
    return [...item.classList].filter((name) =>
      /^(bg-|ring|shadow-|border|outline-(?!none$))/.test(name)
    );
  } finally {
    view.unmount();
  }
}

test("a requirement, a check and a post carry no fill across the row; only the selected row has one, quiet and with no ring", () => {
  const nodes = sampleNodes();
  const rows = {
    check: rowIdOf("check", IDS.c1),
    post: rowIdOf("comment", IDS.post),
    requirement: rowIdOf("requirement", IDS.r1),
  };
  for (const [kind, id] of Object.entries(rows)) {
    expect(boxPaint(nodes, id, false), `the ${kind} row, not selected`).toEqual([]);
    expect(boxPaint(nodes, id, true), `the ${kind} row, selected`).toEqual(["bg-page-selected"]);
  }
});

test("a question whose resolution is null stands open, and a resolution whose parts have the wrong shape closes it with only those parts left out", () => {
  const id = rowIdOf("ask", IDS.q2);
  const question = treeNode({ id: IDS.q2, kind: "ask", text: "Which order?" });
  const closedBy = (resolution: unknown) => {
    const view = drawnRow([{ ...question, resolution } as unknown as ConversationNode], id);
    try {
      const state = view.container.querySelector("[data-tree-label] [data-node-state]");
      return {
        kind: state?.getAttribute("data-node-state"),
        reason: view.container.querySelector("[data-tree-reason]"),
        words: state?.textContent,
      };
    } finally {
      view.unmount();
    }
  };
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  try {
    expect(closedBy(null)).toEqual({
      kind: "unanswered",
      reason: null,
      words: NODE_STATE_WORDS.ask.open,
    });
    expect(closedBy({ at: null, by: null, kind: "declined", reason: null })).toEqual({
      kind: "declined",
      reason: null,
      words: TREE_WORDS.closed.declined,
    });
    expect(closedBy({ at: 5, by: { id: 3 }, kind: {}, reason: ["no"] })).toEqual({
      kind: "resolved",
      reason: null,
      words: TREE_WORDS.closed.resolved,
    });
  } finally {
    asks.mockRestore();
  }
});

test("an answer whose author has the wrong shape shows its time and words and no name", async () => {
  const question = treeNode({ id: IDS.q2, kind: "ask", text: "Which order?" });
  const node = {
    ...question,
    answer: { at: "2026-12-20T11:00:00Z", by: null, selected: [], text: "Oldest first." },
  } as unknown as ConversationNode;
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const view = drawnRow([node], answerRowId(rowIdOf("ask", IDS.q2)));
  try {
    const label = view.container.querySelector("[data-tree-label]");
    expect(label?.querySelector("[data-node-author]")).toBeNull();
    expect(label?.querySelector("[data-node-time]")?.textContent).toBe(
      shortDay("2026-12-20T11:00:00Z")
    );
    expect(label?.querySelector("[data-node-byline]")?.textContent).not.toContain("·");
    await waitFor(() => expect(view.container.textContent).toContain("Oldest first."));
  } finally {
    view.unmount();
    asks.mockRestore();
  }
});

const QUOTED = "Read this before the morning run.";

for (const [what, node, offered] of [
  ["a post", treeNode({ id: IDS.post, kind: "comment", text: QUOTED }), true],
  ["an answered question", answered(treeNode({ id: IDS.q1, kind: "ask", text: QUOTED })), true],
  ["a question with no answer", treeNode({ id: IDS.q1, kind: "ask", text: QUOTED }), false],
  ["a message", treeNode({ id: "m-1", kind: "message", text: QUOTED }), false],
] as const) {
  test(`words selected in ${what} are ${offered ? "" : "not "}offered for a quote`, async () => {
    const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
    const view = drawnRow([node], rowIdOf(node.kind, node.id), false, true);
    try {
      const words = await waitFor(() => within(view.container).getByText(QUOTED));
      window.getSelection()?.selectAllChildren(words);
      expect(quotableSelection() !== null).toBe(offered);
    } finally {
      window.getSelection()?.removeAllRanges();
      view.unmount();
      asks.mockRestore();
    }
  });
}
