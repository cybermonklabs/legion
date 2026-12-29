import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, waitFor, within } from "@testing-library/react";

import type { ReactNode } from "react";

import { api } from "../../api/client";
import { NO_NEAR_CARDS } from "../../lib/near-cards";
import { NoTooltips } from "../issue-page/NoTooltips";
import { assembleTree, rowIdOf } from "./assemble";
import { type RowHands, TreeRowItem } from "./TreeRow";
import { AGENT, answered, IDS, sampleAsks, treeNode } from "./tree-fixtures";

const HANDS: RowHands = {
  act: () => undefined,
  answer: () => undefined,
  draft: () => undefined,
  leave: () => undefined,
  stopAnswer: () => undefined,
};

function drawn(
  node: ReturnType<typeof treeNode>,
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
          here={false}
          issueKey="CORE-1"
          maySettle={false}
          mayWrite={false}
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

function byLine(author: typeof AGENT, wrap: (node: ReactNode) => ReactNode): Promise<string> {
  return drawn(
    treeNode({ author: [author], id: IDS.q1, kind: "ask", text: "Which order?" }),
    wrap,
    '[data-tree-field="by"]'
  );
}

test("a decided question's margin says only that it is decided, never the chosen option, which it would cut", async () => {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  try {
    const margin = await drawn(
      answered(treeNode({ author: [AGENT], id: IDS.q1, kind: "ask", text: "Which order?" }), {
        selected: ["A rather long option that the margin cannot hold"],
      }),
      (node) => <NoTooltips>{node}</NoTooltips>,
      "[data-tree-margin]"
    );
    expect(margin).toBe("decided");
  } finally {
    asks.mockRestore();
  }
});

test("an option's description stands on its line after its label, and the option's accessible name holds both, as the ask card's does", async () => {
  const node = treeNode({ author: [AGENT], id: IDS.q1, kind: "ask", text: "When do we meet?" });
  const [ask] = sampleAsks([node]);
  if (ask === undefined) throw new Error("the fixture made no ask");
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([
    {
      ...ask,
      options: [{ description: "09:00 in my time zone", label: "Morning" }, { label: "Evening" }],
    },
  ]);
  try {
    const found = await drawn(
      node,
      (row) => <NoTooltips>{row}</NoTooltips>,
      (container) => {
        const radios = within(container);
        if (radios.queryAllByRole("radio").length === 0) return "";
        const morning = radios.queryAllByRole("radio", { name: "Morning 09:00 in my time zone" });
        const evening = radios.queryAllByRole("radio", { name: "Evening" });
        const line = morning[0]?.querySelector("[data-tree-option-description]")?.textContent;
        return `${morning.length},${evening.length},${line ?? ""}`;
      },
      true
    );
    expect(found).toBe("1,1, 09:00 in my time zone");
  } finally {
    asks.mockRestore();
  }
});

test("an agent is named by its session's title, and an agent with no title is called an agent, never by its id", async () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const states = spyOn(api, "listAgentStates").mockResolvedValue([] as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  try {
    const page = (node: ReactNode) => <NoTooltips>{node}</NoTooltips>;
    const untitled = await byLine(AGENT, page);
    expect(untitled).toContain("An agent");
    expect(untitled).not.toContain("session:");
    const titled = await byLine({ ...AGENT, origin: { session_title: "Architect" } }, page);
    expect(titled).toContain("Architect");
    const bare = await byLine(AGENT, (node) => node);
    expect(bare).toContain("session:");
  } finally {
    agents.mockRestore();
    states.mockRestore();
    asks.mockRestore();
  }
});
