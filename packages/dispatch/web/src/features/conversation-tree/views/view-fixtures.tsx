import { spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";

import { ApiError, api } from "../../../api/client";

import { answerRowId, assembleTree } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { rowIdOf } from "../row-id";
import { answered, KEY, READER, treeNode } from "../tree-fixtures";
import { TreeView, type TreeViewName } from "./TreeView";
import type { ViewStep } from "./view-parts";

export const VIEW_IDS = {
  c1: "0d3e7a91-5b24-4c8f-9e16-7a2b4c9d0e51",
  c2: "4f8b1c62-3a95-4e07-b2d4-8c6e1f3a5b70",
  cGone: "7a2c9e14-6d38-4b51-8f07-1e4b6c8d2a93",
  constraint: "e5b1d8a3-2c47-4f96-a0e2-9d3c7b5e1f48",
  post: "c-view-post",
  q1: "a-view-1",
  q2: "a-view-2",
  q3: "a-view-3",
  r1: "2b6d9f13-8e45-4a71-9c02-5f3e8b1d6a27",
  r2: "8c4a2e75-1d96-4b38-a5f0-3e7c9b2d4f61",
  r3: "5e9f3b28-7c14-4d62-8a91-0b6d4e2f7c35",
  r4: "1a7c5e93-4b28-4f06-9d3e-6c2a8f0b4e19",
  rGone: "9d1b6f47-2e83-4c95-b7a0-4f8e2c6d1b53",
  reply: "c-view-reply",
} as const;

export const VIEW_ROWS = {
  answer1: answerRowId(rowIdOf("ask", VIEW_IDS.q1)),
  answer2: answerRowId(rowIdOf("ask", VIEW_IDS.q2)),
  c1: rowIdOf("check", VIEW_IDS.c1),
  c2: rowIdOf("check", VIEW_IDS.c2),
  cGone: rowIdOf("check", VIEW_IDS.cGone),
  constraint: rowIdOf("constraint", VIEW_IDS.constraint),
  post: rowIdOf("comment", VIEW_IDS.post),
  q1: rowIdOf("ask", VIEW_IDS.q1),
  q2: rowIdOf("ask", VIEW_IDS.q2),
  q3: rowIdOf("ask", VIEW_IDS.q3),
  r1: rowIdOf("requirement", VIEW_IDS.r1),
  r2: rowIdOf("requirement", VIEW_IDS.r2),
  r3: rowIdOf("requirement", VIEW_IDS.r3),
  r4: rowIdOf("requirement", VIEW_IDS.r4),
  rGone: rowIdOf("requirement", VIEW_IDS.rGone),
} as const;

const address = (kind: string, id: string): string => `dispatch://${kind}/${id}`;

export const LONG_REQUIREMENT =
  "A requirement stands under the answer or the post that caused it, and the outline draws it there with its words whole.\n\nWhen a reader opens the Spec, every requirement that nobody rejected is there in the order of the tree, and none of its sentences is cut, folded or put behind a press: a requirement that runs to three paragraphs is read as three paragraphs, the last sentence included.";

export function viewNodes(): ConversationNode[] {
  const q1 = answered(
    treeNode({
      id: VIEW_IDS.q1,
      kind: "ask",
      made_at: "2026-12-20T10:00:00Z",
      text: "Where should a requirement stand: under the answer that caused it, or in a list of its own?",
    }),
    {
      selected: ["Under the answer"],
      text: "Under the answer. I want to see the words that asked for each requirement without opening a second page.",
    }
  );
  const r1 = treeNode(
    {
      id: VIEW_IDS.r1,
      kind: "requirement",
      made_at: "2026-12-20T11:05:00Z",
      state: "proposed",
      text: LONG_REQUIREMENT,
    },
    q1
  );
  const c1 = treeNode(
    {
      attributes: {
        negative_control: "every requirement is drawn at the root of the tree.",
        when: "before_merge",
      },
      id: VIEW_IDS.c1,
      kind: "check",
      made_at: "2026-12-20T11:06:00Z",
      serves: [address("requirement", VIEW_IDS.r1), address("requirement", VIEW_IDS.r2)],
      state: "settled",
      text: "A row test reads the outline and finds each requirement under its source answer.",
    },
    r1
  );
  const q2 = answered(
    treeNode({
      id: VIEW_IDS.q2,
      kind: "ask",
      made_at: "2026-12-20T12:00:00Z",
      text: "On a wide screen, should a requirement and its source stand side by side?",
    }),
    {
      selected: ["Side by side"],
      text: "Side by side on a desktop, one under the other on the folding phone.",
    }
  );
  const r2 = treeNode(
    {
      id: VIEW_IDS.r2,
      informed_by: [`dispatch://${KEY}/ask/${VIEW_IDS.q2}`],
      kind: "requirement",
      made_at: "2026-12-20T12:05:00Z",
      state: "settled",
      text: "The Spec shows beside each requirement the person's words that caused it.",
    } as Partial<ConversationNode> & Pick<ConversationNode, "id" | "kind" | "text">,
    q1
  );
  const rGone = treeNode(
    {
      id: VIEW_IDS.rGone,
      kind: "requirement",
      made_at: "2026-12-20T12:10:00Z",
      state: "gone",
      text: "Requirements are listed in a table of their own at the end of the page.",
    },
    q1
  );
  const reply = treeNode(
    {
      author: [READER],
      id: VIEW_IDS.reply,
      kind: "comment",
      made_at: "2026-12-20T12:20:00Z",
      text: "No table: I rejected that one.",
    },
    q1
  );
  const r3 = treeNode(
    {
      id: VIEW_IDS.r3,
      informed_by: [`dispatch://constraint/${VIEW_IDS.constraint}`],
      kind: "requirement",
      made_at: "2026-12-20T12:30:00Z",
      state: "settled",
      text: "At 800 px wide, a requirement and its source stand one under the other.",
    } as Partial<ConversationNode> & Pick<ConversationNode, "id" | "kind" | "text">,
    q2
  );
  const q3 = treeNode({
    id: VIEW_IDS.q3,
    kind: "ask",
    made_at: "2026-12-21T09:00:00Z",
    text: "Should the views show who wrote each requirement?",
  });
  const post = treeNode({
    author: [READER],
    id: VIEW_IDS.post,
    kind: "comment",
    made_at: "2026-12-21T10:00:00Z",
    text: "A check that nobody can make fail is worth nothing to me.",
  });
  const r4 = treeNode(
    {
      id: VIEW_IDS.r4,
      kind: "requirement",
      made_at: "2026-12-21T10:05:00Z",
      state: "settled",
      text: "Each check names how it could fail.",
    },
    post
  );
  const c2 = treeNode(
    {
      attributes: {
        negative_control: "a check without a negative control is put before the lint.",
        when: "after_merge",
      },
      id: VIEW_IDS.c2,
      kind: "check",
      made_at: "2026-12-21T10:06:00Z",
      serves: [address("requirement", VIEW_IDS.r4)],
      state: "proposed",
      text: "A lint reads every check and refuses one without a negative control.",
    },
    r4
  );
  const cGone = treeNode(
    {
      id: VIEW_IDS.cGone,
      kind: "check",
      made_at: "2026-12-21T10:07:00Z",
      serves: [address("requirement", VIEW_IDS.r4)],
      state: "gone",
      text: "A reviewer reads each check by eye.",
    },
    r4
  );
  const constraint = treeNode({
    author: [READER],
    id: VIEW_IDS.constraint,
    kind: "constraint",
    made_at: "2026-12-22T08:00:00Z",
    text: "Nothing on the page moves when a row is accepted. A reader who has found their place keeps it: the row they read stays where it was, and no list above it grows or shrinks under their eyes.",
  });
  return [q1, r1, c1, r2, rGone, reply, q2, r3, q3, post, r4, c2, cGone, constraint];
}

export interface DrawnView {
  readonly container: HTMLElement;
  readonly opened: readonly string[];
  readonly openedSteps: readonly string[];
  readonly redraw: (nodes: ConversationNode[]) => void;
  readonly unmount: () => void;
  readonly part: (attribute: string, id: string) => HTMLElement;
  readonly ids: (attribute: string, within?: HTMLElement) => readonly string[];
}

export const stepHref = (stepId: string): string => `/issues/${KEY}/plan#b-${stepId}`;

export function stepBlock(id: string, words: string, serves: readonly string[]): string {
  return `:::plan_task{#${id} serves="${serves.join(" ")}"}\n${words}\n:::`;
}

export function viewStep(
  id: string,
  words: string,
  served: readonly string[],
  runs?: ViewStep["runs"]
): ViewStep {
  const serves = served.map((requirement) => address("requirement", requirement));
  return {
    id,
    runs,
    serves,
    source: undefined,
    text: stepBlock(id, words, serves),
    tree: undefined,
  };
}

export function drawView(
  view: TreeViewName,
  {
    maySettle = true,
    nodes = viewNodes(),
    hrefOf,
    steps,
  }: {
    maySettle?: boolean;
    nodes?: ConversationNode[];
    hrefOf?: (rowId: string) => string;
    steps?: readonly ViewStep[];
  } = {}
): DrawnView {
  const opened: string[] = [];
  const openedSteps: string[] = [];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const viewOf = (held: ConversationNode[]) => (
    <QueryClientProvider client={client}>
      <TreeView
        hrefOf={hrefOf}
        issueKey={KEY}
        maySettle={maySettle}
        onOpen={(id) => opened.push(id)}
        plan={
          steps === undefined
            ? undefined
            : { hrefOf: stepHref, onOpen: (id) => openedSteps.push(id), steps }
        }
        tree={assembleTree(held)}
        view={view}
      />
    </QueryClientProvider>
  );
  const drawn = render(viewOf(nodes));
  const part = (attribute: string, id: string): HTMLElement => {
    const found = drawn.container.querySelector<HTMLElement>(`[${attribute}="${id}"]`);
    if (found === null) throw new Error(`the ${view} view draws no ${attribute} for ${id}`);
    return found;
  };
  const ids = (attribute: string, within: HTMLElement = drawn.container): readonly string[] =>
    [...within.querySelectorAll(`[${attribute}]`)].map(
      (each) => each.getAttribute(attribute) ?? ""
    );
  return {
    container: drawn.container,
    ids,
    opened,
    openedSteps,
    part,
    redraw: (held) => drawn.rerender(viewOf(held)),
    unmount: drawn.unmount,
  };
}

export function refuseReads(): () => void {
  const get = spyOn(api, "get").mockImplementation((async () => {
    throw new ApiError(404, { code: "NOT_FOUND" });
  }) as never);
  return () => get.mockRestore();
}

export function wordsOf(element: Element): string {
  return (element.textContent ?? "").replace(/\s+/g, " ");
}
